import {
  ArrowUpRight,
  AppWindow,
  FileText,
  Link2,
  Music,
  Play,
  Radio,
  ShoppingBag,
  Sparkles,
  Video,
} from "lucide-react";
import { useLocale } from "@/locales/runtime";
import { conversationText } from "@/locales/conversation";
import { formatMessage } from "@/locales/format-message";
import { durationText, hostOf, type Link, type LinkKind, type LinkMetrics } from "@/lib/message-payload";
import { cn, mediaHref } from "@/lib/utils";
import { formatCompactCount } from "./card-frame";

function buildMetricParts(metrics?: LinkMetrics): string[] {
  if (!metrics) return [];
  const parts: string[] = [];
  if (metrics.viewers !== undefined) {
    parts.push(formatMessage(conversationText.viewersCount, { count: formatCompactCount(metrics.viewers) }));
  }
  if (metrics.views !== undefined) {
    parts.push(formatMessage(conversationText.viewsCount, { count: formatCompactCount(metrics.views) }));
  }
  if (metrics.likes !== undefined) {
    parts.push(formatMessage(conversationText.likesCount, { count: formatCompactCount(metrics.likes) }));
  }
  if (metrics.comments !== undefined) {
    parts.push(formatMessage(conversationText.commentsCount, { count: formatCompactCount(metrics.comments) }));
  }
  if (metrics.shares !== undefined) {
    parts.push(formatMessage(conversationText.sharesCount, { count: formatCompactCount(metrics.shares) }));
  }
  if (metrics.sold !== undefined) {
    parts.push(formatMessage(conversationText.soldCount, { count: formatCompactCount(metrics.sold) }));
  }
  return parts;
}

function kindMeta(kind: LinkKind) {
  switch (kind) {
    case "video":
      return { Icon: Video, label: conversationText.videoCard };
    case "live":
      return { Icon: Radio, label: conversationText.liveCard };
    case "product":
      return { Icon: ShoppingBag, label: conversationText.productCard };
    case "post":
      return { Icon: Sparkles, label: conversationText.postCard };
    case "music":
      return { Icon: Music, label: conversationText.musicCard };
    case "app":
      return { Icon: AppWindow, label: conversationText.appCard };
    default:
      return { Icon: Link2, label: conversationText.linkCard };
  }
}

function CardFooter({ link, kind }: { link: Link; kind: LinkKind }) {
  const { Icon, label } = kindMeta(kind);
  const iconHref = mediaHref(link.icon);
  const host = link.url ? hostOf(link.url) : "";
  const sourceLabel =
    [link.source, kind !== "article" ? label : undefined, host]
      .filter((part, idx, arr) => Boolean(part) && arr.indexOf(part) === idx)
      .join(" · ") || label;

  return (
    <div className="flex items-center justify-between gap-2 border-t border-border-subtle px-3 py-1.5 text-[11px] text-muted-foreground">
      <span className="flex min-w-0 items-center gap-1.5">
        {iconHref ? (
          <img src={iconHref} alt="" referrerPolicy="no-referrer" className="size-3.5 shrink-0 rounded-chip object-cover" />
        ) : (
          <Icon className="size-3.5 shrink-0" aria-hidden />
        )}
        <span className="truncate">{sourceLabel}</span>
      </span>
      {link.url && <ArrowUpRight className="size-3 shrink-0" aria-hidden />}
    </div>
  );
}

/**
 * LinkCard renders shared links and rich external cards across all seven link.kind layouts:
 * article, video, live, product, post, music, and app.
 */
export function LinkCard({ link }: { link: Link }) {
  useLocale();
  const kind: LinkKind = link.kind ?? "article";
  const thumbHref = mediaHref(link.thumbnail);
  const authorAvatarHref = mediaHref(link.author?.avatar);
  const title = link.title || link.url || conversationText.linkCard;
  const metrics = buildMetricParts(link.metrics);
  const duration = durationText(link.durationMs);

  const wrapperClass = cn(
    "block max-w-full overflow-hidden rounded-card border bg-card transition-colors",
    kind === "music" ? "w-[360px]" : "w-[380px]",
    link.url && "hover:bg-hover focus-visible:ring-2 focus-visible:ring-ring outline-none",
  );

  let inner: React.ReactNode;

  if (kind === "video") {
    const thumbSizeClass =
      link.aspectRatio !== undefined && link.aspectRatio < 0.85
        ? "h-[112px] w-[68px]"
        : link.aspectRatio !== undefined && link.aspectRatio <= 1.15
          ? "size-[88px]"
          : "h-[88px] w-[124px]";
    inner = (
      <>
        <div className="flex gap-3 p-3">
          {thumbHref && (
            <div className={cn("relative shrink-0 overflow-hidden rounded-control bg-muted", thumbSizeClass)}>
              <img src={thumbHref} alt="" referrerPolicy="no-referrer" className="size-full object-cover" />
              <span className="absolute inset-0 flex items-center justify-center">
                <span className="inline-flex size-8 items-center justify-center rounded-pill bg-media-overlay text-media-overlay-foreground">
                  <Play className="ml-0.5 size-3.5 fill-current" aria-hidden />
                </span>
              </span>
              {duration && (
                <span className="absolute right-1.5 bottom-1.5 rounded-chip bg-media-overlay px-1 py-0.5 text-[10px] font-medium text-media-overlay-foreground tabular">
                  {duration}
                </span>
              )}
            </div>
          )}
          <div className="grid min-w-0 flex-1 content-between gap-1">
            <span className="line-clamp-2 text-sm font-medium leading-snug text-foreground wrap-anywhere">
              {title}
            </span>
            {link.author?.name && (
              <span className="flex items-center gap-1.5 text-xs text-muted-foreground">
                {authorAvatarHref && (
                  <img src={authorAvatarHref} alt="" referrerPolicy="no-referrer" className="size-4 rounded-pill object-cover" />
                )}
                <span className="truncate">{link.author.name}</span>
              </span>
            )}
            {metrics.length > 0 && (
              <span className="truncate text-[11px] text-muted-foreground tabular">{metrics.slice(0, 3).join(" · ")}</span>
            )}
          </div>
        </div>
        <CardFooter link={link} kind={kind} />
      </>
    );
  } else if (kind === "live") {
    const isLive = link.status === "live";
    const statusLabel =
      link.status === "ended"
        ? conversationText.liveEnded
        : link.status === "scheduled"
          ? conversationText.liveScheduled
          : isLive
            ? conversationText.liveBadge
            : conversationText.liveCard;
    inner = (
      <>
        {thumbHref && (
          <div className="relative aspect-16/9 w-full overflow-hidden bg-muted">
            <img src={thumbHref} alt="" referrerPolicy="no-referrer" className="size-full object-cover" />
            <span
              className={cn(
                "absolute top-2.5 left-2.5 inline-flex items-center gap-1 rounded-chip px-2 py-0.5 text-[11px] font-semibold",
                isLive ? "bg-destructive text-destructive-foreground" : "bg-media-overlay text-media-overlay-foreground",
              )}
            >
              {statusLabel}
            </span>
            <span className="absolute inset-0 flex items-center justify-center">
              <span className="inline-flex size-10 items-center justify-center rounded-pill bg-media-overlay text-media-overlay-foreground">
                <Play className="ml-0.5 size-4 fill-current" aria-hidden />
              </span>
            </span>
          </div>
        )}
        <div className="grid gap-1 p-3">
          {!thumbHref && (
            <span
              className={cn(
                "w-fit rounded-chip px-2 py-0.5 text-[11px] font-semibold",
                isLive ? "bg-destructive text-destructive-foreground" : "bg-muted text-muted-foreground",
              )}
            >
              {statusLabel}
            </span>
          )}
          <span className="line-clamp-2 text-sm font-medium text-foreground wrap-anywhere">{title}</span>
          {(link.author?.name || metrics.length > 0) && (
            <span className="truncate text-xs text-muted-foreground tabular">
              {[link.author?.name, ...metrics.slice(0, 2)].filter(Boolean).join(" · ")}
            </span>
          )}
        </div>
        <CardFooter link={link} kind={kind} />
      </>
    );
  } else if (kind === "product") {
    inner = (
      <>
        <div className="flex gap-3 p-3">
          {thumbHref && (
            <div className="size-20 shrink-0 overflow-hidden rounded-control bg-muted">
              <img src={thumbHref} alt="" referrerPolicy="no-referrer" className="size-full object-cover" />
            </div>
          )}
          <div className="grid min-w-0 flex-1 content-between gap-1">
            <span className="line-clamp-2 text-sm font-medium leading-snug text-foreground wrap-anywhere">
              {title}
            </span>
            {link.description && (
              <span className="line-clamp-1 text-xs text-muted-foreground wrap-anywhere">{link.description}</span>
            )}
            <div className="flex items-baseline gap-2">
              {link.price && <span className="text-sm font-semibold text-money-foreground tabular">{link.price}</span>}
              {metrics.length > 0 && (
                <span className="truncate text-[11px] text-muted-foreground tabular">{metrics[0]}</span>
              )}
            </div>
          </div>
        </div>
        <CardFooter link={link} kind={kind} />
      </>
    );
  } else if (kind === "music") {
    inner = (
      <div className="flex items-center gap-3 p-3">
        <div className="relative flex size-12 shrink-0 items-center justify-center overflow-hidden rounded-control bg-muted">
          {thumbHref ? (
            <img src={thumbHref} alt="" referrerPolicy="no-referrer" className="size-full object-cover" />
          ) : (
            <Music className="size-5 text-muted-foreground" aria-hidden />
          )}
        </div>
        <div className="grid min-w-0 flex-1 gap-0.5">
          <span className="truncate text-sm font-medium text-foreground">{title}</span>
          <span className="truncate text-xs text-muted-foreground">
            {[link.author?.name, link.description, link.source].filter(Boolean).join(" · ")}
          </span>
        </div>
        {duration && <span className="shrink-0 text-xs text-muted-foreground tabular">{duration}</span>}
        {link.url && <ArrowUpRight className="size-3.5 shrink-0 text-muted-foreground" aria-hidden />}
      </div>
    );
  } else if (kind === "app" || kind === "post") {
    inner = (
      <>
        <div className="grid gap-1.5 p-3">
          {(link.author?.name || link.source) && (
            <div className="flex items-center gap-1.5 text-xs text-muted-foreground">
              {authorAvatarHref && (
                <img src={authorAvatarHref} alt="" referrerPolicy="no-referrer" className="size-4 rounded-pill object-cover" />
              )}
              <span className="truncate font-medium text-foreground/80">{link.author?.name || link.source}</span>
              {link.author?.handle && <span className="truncate text-muted-foreground">{link.author.handle}</span>}
            </div>
          )}
          <span className="line-clamp-2 text-sm font-medium text-foreground wrap-anywhere">{title}</span>
          {link.description && (
            <span className="line-clamp-3 text-xs leading-relaxed text-muted-foreground whitespace-pre-wrap wrap-anywhere">
              {link.description}
            </span>
          )}
          {thumbHref && (
            <div className="mt-1 aspect-16/9 w-full overflow-hidden rounded-control bg-muted">
              <img src={thumbHref} alt="" referrerPolicy="no-referrer" className="size-full object-cover" />
            </div>
          )}
          {metrics.length > 0 && (
            <span className="text-[11px] text-muted-foreground tabular">{metrics.slice(0, 3).join(" · ")}</span>
          )}
        </div>
        <CardFooter link={link} kind={kind} />
      </>
    );
  } else {
    inner = (
      <>
        <div className="flex gap-3 p-3">
          <div className="grid min-w-0 flex-1 gap-1">
            <span className="line-clamp-2 text-sm font-medium leading-snug text-foreground wrap-anywhere">
              {title}
            </span>
            {link.description && (
              <span className="line-clamp-3 text-xs leading-relaxed text-muted-foreground whitespace-pre-wrap wrap-anywhere">
                {link.description}
              </span>
            )}
            {metrics.length > 0 && (
              <span className="text-[11px] text-muted-foreground tabular">{metrics.slice(0, 3).join(" · ")}</span>
            )}
          </div>
          {thumbHref && (
            <div className="size-16 shrink-0 overflow-hidden rounded-control bg-muted">
              <img src={thumbHref} alt="" referrerPolicy="no-referrer" className="size-full object-cover" />
            </div>
          )}
          {!thumbHref && !link.url && (
            <span className="flex size-10 shrink-0 items-center justify-center rounded-control bg-muted text-muted-foreground">
              <FileText className="size-4" aria-hidden />
            </span>
          )}
        </div>
        <CardFooter link={link} kind={kind} />
      </>
    );
  }

  if (link.url) {
    return (
      <a href={link.url} target="_blank" rel="noreferrer noopener" className={wrapperClass}>
        {inner}
      </a>
    );
  }
  return <div className={wrapperClass}>{inner}</div>;
}
