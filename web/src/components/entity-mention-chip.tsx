import { useContext, useState, type MouseEvent, type ReactNode } from "react";
import { QueryClientContext, useQuery } from "@tanstack/react-query";
import { Link, useRouter } from "@tanstack/react-router";
import { FileText, Folder, LayoutDashboard, Lock, MessageSquare, MessagesSquare, Puzzle, Table2 } from "lucide-react";
import { HoverCard } from "radix-ui";
import { useEvidencePeek } from "@/components/evidence-peek";
import { avatarSrc } from "@/components/source-avatar";
import { Avatar, Badge } from "@/components/ui/display";
import { client, unwrap, type Schemas } from "@/lib/api";
import { cn, formatRelative } from "@/lib/utils";
import { basename, parseChannelReference, parseRouterTarget, workspaceLink } from "@/lib/workspace";
import {
  isRedactedURI,
  sessionURIFromReference,
  useWorkspaceRefs,
  type WorkspaceRefs,
} from "@/lib/workspace-refs";
import { entitiesText as entities } from "@/locales/entities";
import { formatMessage } from "@/locales/format-message";
import { tableText as wt } from "@/locales/workspace";

export type EntityMentionKind = "identity" | "message" | "session" | "file" | "relation";

export type EntityMentionChipProps = {
  kind: EntityMentionKind;
  id: string;
  refs?: WorkspaceRefs;
  name?: string;
  path?: string;
  itemKind?: string;
  tableID?: string;
  duplicate?: boolean;
  unavailable?: boolean;
  follow?: boolean;
  onNavigate?: (path: string) => void;
  remove?: () => void;
  className?: string;
};

type IdentityDetail = Schemas["http.IdentityDetailResp"];

const shortID = (id: string) => id.slice(-6);

function fileDisplayName(path: string, kind?: string) {
  const name = basename(path);
  if (kind === "document") return name.replace(/\.md$/, "");
  if (kind === "table") return name.replace(/\.data$/, "");
  return name;
}

function MentionLink({ href, children, className, onClick, onNavigate }: {
  href: string;
  children: ReactNode;
  className?: string;
  onClick?: (event: MouseEvent<HTMLAnchorElement>) => void;
  onNavigate?: (path: string) => void;
}) {
  const router = useRouter({ warn: false });
  const classes = cn("underline-offset-2 hover:underline focus-visible:underline", className);
  const handleClick = onNavigate
    ? (event: MouseEvent<HTMLAnchorElement>) => {
        onClick?.(event);
        if (event.defaultPrevented || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey || event.button !== 0) return;
        event.preventDefault();
        onNavigate(href);
      }
    : onClick;
  if (router && !onNavigate) {
    const target = parseRouterTarget(href);
    return (
      <Link to={target.to as never} search={target.search as never} hash={target.hash} className={classes} onClick={handleClick}>
        {children}
      </Link>
    );
  }
  return <a href={href} className={classes} onClick={handleClick}>{children}</a>;
}

function IdentityHoverHeader({
  uri,
  name,
  avatarURL,
  kindLabel,
  subtitle,
}: {
  uri: string;
  name: string;
  avatarURL?: string;
  kindLabel: string;
  subtitle: string;
}) {
  return (
    <div className="flex items-start gap-2.5">
      <Avatar size={36} src={avatarSrc(avatarURL)} name={name} id={uri} />
      <div className="min-w-0 flex-1">
        <div className="flex items-center gap-1.5">
          <span className="truncate text-sm font-medium text-foreground">{name}</span>
          <Badge tone="neutral" className="shrink-0 px-1.5 py-0 text-[10px]">{kindLabel}</Badge>
        </div>
        {subtitle && <p className="mt-0.5 truncate text-xs text-muted-foreground">{subtitle}</p>}
      </div>
    </div>
  );
}

function IdentityHoverBodyWithQuery({
  uri,
  name,
  avatarURL,
  kindLabel,
  channelName,
  subtitle,
  open,
}: {
  uri: string;
  name: string;
  avatarURL?: string;
  kindLabel: string;
  channelName?: string;
  subtitle: string;
  open: boolean;
}) {
  const detailQuery = useQuery({
    queryKey: ["identity-mention-detail", uri],
    enabled: open,
    queryFn: async ({ signal }) => unwrap<IdentityDetail>(
      client.GET("/api/v1/identities/detail", { params: { query: { uri } }, signal }),
    ),
    staleTime: 60_000,
    retry: false,
  });

  const detail = detailQuery.data;
  const note = detail?.note?.trim() || detail?.summary?.trim();
  const lastActive = formatRelative(detail?.lastActivityAt);
  const hasMeta = (detail?.refCount ?? 0) > 0 || Boolean(lastActive);
  const originName = detail?.originMorningName?.trim();
  const resolvedChannel = channelName || detail?.channelName || detail?.accounts?.[0]?.channelName || detail?.channelID || "";
  const resolvedSubtitle = originName && resolvedChannel
    ? `${resolvedChannel} · ${originName}`
    : subtitle;

  let statusBadge: { label: string; tone: "success" | "neutral" | "warning"; desc?: string } | null = null;
  if (detail) {
    if (detail.orphaned) {
      if (detail.archiveReason === "channel_removed") {
        statusBadge = {
          label: entities.mentionStatusRemoved,
          tone: "warning",
          desc: entities.mentionStatusArchivedDesc,
        };
      } else if (detail.archiveReason === "channel_disabled") {
        statusBadge = {
          label: entities.mentionStatusDisabled,
          tone: "warning",
          desc: entities.mentionStatusArchivedDesc,
        };
      } else {
        statusBadge = {
          label: entities.archiveReasonSourceMissing,
          tone: "neutral",
          desc: entities.mentionStatusMissingDesc,
        };
      }
    } else if (detail.channelOnline === false) {
      const hasBackupHistory = Boolean(detail.historyReadable) && detail.connectionState === "channel_offline";
      statusBadge = {
        label: entities.mentionStatusOffline,
        tone: "neutral",
        desc: hasBackupHistory ? entities.mentionStatusOfflineBackupDesc : entities.mentionStatusOfflineDesc,
      };
    } else if (detail.channelOnline === true) {
      statusBadge = {
        label: entities.mentionStatusOnline,
        tone: "success",
      };
    }
  }

  return (
    <>
      <IdentityHoverHeader
        uri={uri}
        name={name}
        avatarURL={avatarURL ?? detail?.avatarURL}
        kindLabel={kindLabel}
        subtitle={resolvedSubtitle}
      />
      {statusBadge && (
        <div className="mt-2 space-y-1 border-t border-border/60 pt-2" data-mention-hover-status="">
          <Badge tone={statusBadge.tone} className="px-1.5 py-0 text-[10px]">
            {statusBadge.label}
          </Badge>
          {statusBadge.desc && (
            <p className="text-[11px] leading-relaxed text-muted-foreground">{statusBadge.desc}</p>
          )}
        </div>
      )}
      {detail && (note || hasMeta) && (
        <div className="mt-2 space-y-1.5 border-t border-border/60 pt-2">
          {note && <p className="line-clamp-3 text-xs leading-relaxed text-muted-foreground">{note}</p>}
          {hasMeta && (
            <div className="flex flex-wrap items-center gap-x-2.5 gap-y-1 text-[11px] text-faint">
              {lastActive && (
                <span>{formatMessage(entities.mentionLastActive, { time: lastActive })}</span>
              )}
              {(detail.refCount ?? 0) > 0 && (
                <span>{formatMessage(entities.refCountBadge, { count: detail.refCount ?? 0 })}</span>
              )}
            </div>
          )}
        </div>
      )}
    </>
  );
}

function IdentityHoverCard({
  uri,
  name,
  avatarURL,
  identityKind,
  channelName,
  sourceID,
  onNavigate,
  trigger,
}: {
  uri: string;
  name: string;
  avatarURL?: string;
  identityKind?: string;
  channelName?: string;
  sourceID?: string;
  onNavigate?: (path: string) => void;
  trigger: ReactNode;
}) {
  const [open, setOpen] = useState(false);
  const queryClient = useContext(QueryClientContext);
  const href = workspaceLink(uri);
  const kindLabel = identityKind === "group" ? entities.groupIdentity : entities.contactIdentity;
  const subtitle = [channelName, sourceID].filter(Boolean).join(" · ");

  return (
    <HoverCard.Root open={open} onOpenChange={setOpen} openDelay={200} closeDelay={100}>
      <HoverCard.Trigger asChild>{trigger}</HoverCard.Trigger>
      <HoverCard.Portal>
        <HoverCard.Content
          side="bottom"
          align="start"
          sideOffset={6}
          onClick={event => event.stopPropagation()}
          onPointerDown={event => event.stopPropagation()}
          className="z-50 w-72 rounded-lg border border-border bg-popover p-3 text-popover-foreground shadow-md outline-none"
        >
          {queryClient ? (
            <IdentityHoverBodyWithQuery
              uri={uri}
              name={name}
              avatarURL={avatarURL}
              kindLabel={kindLabel}
              channelName={channelName}
              subtitle={subtitle}
              open={open}
            />
          ) : (
            <IdentityHoverHeader
              uri={uri}
              name={name}
              avatarURL={avatarURL}
              kindLabel={kindLabel}
              subtitle={subtitle}
            />
          )}
          {href && (
            <div className="mt-2.5 flex justify-end border-t border-border/60 pt-2">
              <MentionLink href={href} onNavigate={onNavigate} className="text-xs font-medium text-primary">
                {entities.openProfile}
              </MentionLink>
            </div>
          )}
        </HoverCard.Content>
      </HoverCard.Portal>
    </HoverCard.Root>
  );
}

const INVISIBLE_LABEL_CHARS = /[\u200B-\u200D\u2060\u2800\u3164\uFEFF]+/g;

/** cleanVisibleLabel strips whitespace and invisible filler characters (e.g. Hangul/Braille fillers, ZWSP) before checking non-empty. */
export function cleanVisibleLabel(value?: string): string {
  if (!value) return "";
  return value.replace(INVISIBLE_LABEL_CHARS, "").trim();
}

export function EntityMentionChip({
  kind,
  id,
  refs: propRefs,
  name: overrideName,
  path: overridePath,
  itemKind: overrideKind,
  tableID: overrideTableID,
  duplicate,
  unavailable: overrideUnavailable,
  follow = false,
  onNavigate,
  remove,
  className,
}: EntityMentionChipProps) {
  const contextRefs = useWorkspaceRefs();
  const refs = propRefs ?? contextRefs;
  const evidencePeek = useEvidencePeek();

  const redacted = isRedactedURI(id);
  let label = overrideName ?? "";
  let icon: ReactNode = null;
  let detail: string | undefined;
  let href: string | undefined;
  let onClick: ((event: MouseEvent<HTMLButtonElement>) => void) | undefined;
  let unavailable = Boolean(overrideUnavailable || redacted);
  let identityMeta: { kind?: string; channelName?: string; sourceID?: string; avatarURL?: string } | undefined;

  if (kind === "identity") {
    const ref = refs.identities?.[id];
    const resolvedKind = overrideKind ?? ref?.kind;
    if (unavailable) {
      label = wt("ReferenceUnavailable");
      icon = <Lock aria-hidden className="size-3 shrink-0 text-muted-foreground" />;
    } else {
      label =
        cleanVisibleLabel(ref?.name)
        || cleanVisibleLabel(overrideName)
        || cleanVisibleLabel(ref?.sourceID)
        || id;
      icon = <Avatar size={16} src={avatarSrc(ref?.avatarURL)} name={label} id={id} />;
      href = follow ? workspaceLink(id) : undefined;
      identityMeta = { kind: resolvedKind, channelName: ref?.channelName, sourceID: ref?.sourceID, avatarURL: ref?.avatarURL };
    }
  } else if (kind === "message" || kind === "session") {
    const sessionURI = sessionURIFromReference(id);
    const sessionRef = sessionURI ? refs.sessions?.[sessionURI] : undefined;
    if (unavailable) {
      label = wt("ReferenceUnavailable");
      icon = <Lock aria-hidden className="size-3 shrink-0 text-muted-foreground" />;
    } else {
      label = kind === "session"
        ? (cleanVisibleLabel(sessionRef?.name)
          || cleanVisibleLabel(overrideName)
          || cleanVisibleLabel(sessionRef?.channelName)
          || wt("SourceSession"))
        : (cleanVisibleLabel(overrideName)
          || cleanVisibleLabel(sessionRef?.name)
          || cleanVisibleLabel(sessionRef?.channelName)
          || wt("SourceMessage"));
      icon = kind === "message"
        ? <MessageSquare aria-hidden className="size-3.5 shrink-0 text-muted-foreground" />
        : <MessagesSquare aria-hidden className="size-3.5 shrink-0 text-muted-foreground" />;
      const targetHref = workspaceLink(id);
      if (kind === "message" && !remove && parseChannelReference(id)?.kind === "message" && evidencePeek.available) {
        onClick = event => {
          event.preventDefault();
          event.stopPropagation();
          if ((event.metaKey || event.ctrlKey) && targetHref) {
            window.open(targetHref, "_blank", "noopener,noreferrer");
            return;
          }
          evidencePeek.openEvidence(id);
        };
      } else if (follow) {
        href = targetHref;
      }
    }
  } else if (kind === "file") {
    const ref = refs.files?.[id];
    const resolvedPath = overridePath ?? ref?.path;
    const resolvedKind = overrideKind ?? ref?.kind ?? (resolvedPath?.endsWith(".data") ? "table" : "document");
    const explicitLabel = cleanVisibleLabel(overrideName);
    unavailable = unavailable || (!resolvedPath && !explicitLabel);
    label = explicitLabel || (resolvedPath ? fileDisplayName(resolvedPath, resolvedKind) : wt("ReferenceUnavailable"));
    const Icon =
      resolvedKind === "plugin"
        ? Puzzle
        : resolvedKind === "directory"
          ? Folder
          : resolvedKind === "table"
            ? Table2
            : resolvedKind === "dashboard"
              ? LayoutDashboard
              : FileText;
    icon = <Icon aria-hidden className="size-3.5 shrink-0 text-muted-foreground" />;
    const pluginMatch = resolvedKind === "plugin" ? /^morning:\/\/plugins\/([^/?#]+)$/.exec(id) : null;
    href = follow && !unavailable
      ? pluginMatch
        ? `/plugins?package=${encodeURIComponent(decodeURIComponent(pluginMatch[1]!))}`
        : (id.startsWith("/") ? workspaceLink(id) : workspaceLink(`morning://files/${encodeURIComponent(id)}`))
      : undefined;
  } else {
    const ref = refs.rows?.[id];
    const explicitLabel = cleanVisibleLabel(overrideName);
    const liveTitle = cleanVisibleLabel(ref?.title);
    const targetTable = overrideTableID ?? ref?.tableID;
    unavailable = unavailable || (ref === undefined && overrideName === undefined);
    label = unavailable ? wt("ReferenceUnavailable") : (explicitLabel || liveTitle || wt("Untitled"));
    detail = !unavailable && duplicate ? shortID(id) : undefined;
    icon = <FileText aria-hidden className="size-3.5 shrink-0 text-muted-foreground" />;
    href = follow && !unavailable && targetTable
      ? workspaceLink(`morning://tables/${encodeURIComponent(targetTable)}/rows/${encodeURIComponent(id)}`)
      : undefined;
  }

  const nameClass = detail ? "min-w-[2.5em] shrink-[2] truncate" : "truncate";
  const interactiveBody = !remove && (Boolean(onClick) || Boolean(href));
  const chip = (
    <span
      data-mention-kind={kind}
      data-mention-unavailable={unavailable ? "true" : undefined}
      className={cn(
        "inline-flex h-5 min-w-0 max-w-full items-center gap-1 overflow-hidden rounded-chip text-sm leading-none",
        !interactiveBody && "px-1.5",
        interactiveBody && detail && "pr-1.5",
        unavailable ? "bg-muted/70 text-muted-foreground" : "bg-muted text-foreground",
        className,
      )}
    >
      {interactiveBody && onClick ? (
        <button
          type="button"
          onClick={onClick}
          className={cn(
            "inline-flex h-full min-w-0 max-w-full cursor-pointer items-center gap-1 underline-offset-2 hover:underline focus-visible:underline",
            detail ? "pl-1.5" : "px-1.5",
          )}
        >
          {icon}
          <span className={nameClass}>{label}</span>
        </button>
      ) : interactiveBody && href ? (
        <MentionLink
          href={href}
          onNavigate={onNavigate}
          className={cn(
            "inline-flex h-full min-w-0 max-w-full items-center gap-1",
            detail ? "pl-1.5" : "px-1.5",
          )}
        >
          {icon}
          <span className={nameClass}>{label}</span>
        </MentionLink>
      ) : (
        <>
          {icon}
          {onClick ? (
            <button
              type="button"
              onClick={onClick}
              className={cn("cursor-pointer underline-offset-2 hover:underline focus-visible:underline", nameClass)}
            >
              {label}
            </button>
          ) : href ? (
            <MentionLink href={href} onNavigate={onNavigate} className={nameClass}>{label}</MentionLink>
          ) : (
            <span className={nameClass}>{label}</span>
          )}
        </>
      )}
      {detail && <span className="min-w-0 shrink truncate text-muted-foreground">{detail}</span>}
      {remove && (
        <button
          type="button"
          aria-label={`${wt("Remove")} ${label}`}
          onClick={remove}
          className="ml-0.5 shrink-0 leading-none"
        >
          ×
        </button>
      )}
    </span>
  );

  if (kind === "identity" && !unavailable && !remove) {
    return (
      <IdentityHoverCard
        uri={id}
        name={label}
        avatarURL={identityMeta?.avatarURL}
        identityKind={identityMeta?.kind}
        channelName={identityMeta?.channelName}
        sourceID={identityMeta?.sourceID}
        onNavigate={onNavigate}
        trigger={chip}
      />
    );
  }

  return chip;
}
