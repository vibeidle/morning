import { useInfiniteQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import {
  Bot,
  ExternalLink,
  FileText,
  MessageSquare,
  Paperclip,
  Search,
  Sparkles,
  Table2,
  Workflow,
  X,
} from "lucide-react";
import { useEffect, useState, type ReactNode } from "react";
import {
  archivedCoverageExclusions,
  buildChannelFallbackNames,
  CoverageNotice,
  mergeCoverages,
} from "@/components/entities/entity-ui";
import { useEvidencePeek } from "@/components/evidence-peek";
import { optionClasses } from "@/components/table/editor-ui";
import { LoadError, Skeleton, Timestamp } from "@/components/ui/display";
import {
  client,
  unwrap,
  type Channel,
  type IdentityContentItem,
  type IdentityContentResp,
  type IdentityDetail,
  type IdentityDetailCoverage,
  type IdentityReferencePreviewField,
} from "@/lib/api";
import { channelLabel } from "@/lib/channels";
import {
  entityKeys,
  formatEntityContentText,
  resolveEntityMemberKey,
  type EntityContentKind,
  type EntityScope,
} from "@/lib/entities";
import { compact } from "@/lib/query";
import { cn, mediaHref } from "@/lib/utils";
import { parseRouterTarget, workspaceLink } from "@/lib/workspace";
import { resolveOptionColorIndex } from "@/lib/workspace-fields";
import { entitiesText } from "@/locales/entities";
import { formatMessage } from "@/locales/format-message";
import { useLocale } from "@/locales/runtime";

function formatFileSize(bytes?: number): string {
  if (!bytes || bytes <= 0) return "";
  if (bytes < 1024) return `${bytes} B`;
  if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KB`;
  return `${(bytes / (1024 * 1024)).toFixed(1)} MB`;
}

function previewFieldValue(field: IdentityReferencePreviewField): string {
  if (typeof field.value === "boolean") {
    return field.value ? entitiesText.booleanYes : entitiesText.booleanNo;
  }
  if (Array.isArray(field.value)) {
    return field.value.map((v) => String(v)).join(", ");
  }
  if (field.value === null || field.value === undefined) return "";
  return String(field.value);
}

function contentBucketMeta(kind: IdentityContentItem["kind"]): { label: string; icon: ReactNode } {
  switch (kind) {
    case "document":
      return {
        label: entitiesText.contentKindDocument,
        icon: <FileText className="size-3.5" aria-hidden />,
      };
    case "table_row":
      return {
        label: entitiesText.contentKindTableRow,
        icon: <Table2 className="size-3.5" aria-hidden />,
      };
    case "chat":
      return {
        label: entitiesText.contentKindChat,
        icon: <Bot className="size-3.5" aria-hidden />,
      };
    case "run":
      return {
        label: entitiesText.contentKindRun,
        icon: <Sparkles className="size-3.5" aria-hidden />,
      };
    case "automation":
      return {
        label: entitiesText.contentKindAutomation,
        icon: <Workflow className="size-3.5" aria-hidden />,
      };
    case "file":
      return {
        label: entitiesText.contentKindFile,
        icon: <Paperclip className="size-3.5" aria-hidden />,
      };
  }
}

function renderContentOpenAction(item: IdentityContentItem): ReactNode {
  const ariaLabel = formatMessage(entitiesText.openContentAria, {
    title: formatEntityContentText(item.title),
  });
  const btnClass =
    "flex size-6 items-center justify-center rounded-control text-muted-foreground transition-colors hover:bg-hover hover:text-foreground";

  if ((item.kind === "document" || item.kind === "table_row") && (item.reference || item.path)) {
    const href = workspaceLink(item.reference || item.path || "");
    if (!href) return null;
    const target = parseRouterTarget(href);
    return (
      <Link
        to={target.to as never}
        search={target.search as never}
        hash={target.hash}
        aria-label={ariaLabel}
        title={ariaLabel}
        className={btnClass}
      >
        <ExternalLink className="size-3.5" aria-hidden />
      </Link>
    );
  }
  if (item.kind === "chat" && item.chatSessionID) {
    return (
      <Link
        to="/assistant/$sessionID"
        params={{ sessionID: item.chatSessionID }}
        aria-label={ariaLabel}
        title={ariaLabel}
        className={btnClass}
      >
        <ExternalLink className="size-3.5" aria-hidden />
      </Link>
    );
  }
  if (item.kind === "run" && item.runID) {
    return (
      <Link
        to="/runs/$runID"
        params={{ runID: item.runID }}
        aria-label={ariaLabel}
        title={ariaLabel}
        className={btnClass}
      >
        <ExternalLink className="size-3.5" aria-hidden />
      </Link>
    );
  }
  if (item.kind === "automation" && item.automationID) {
    return (
      <Link
        to="/automations/$automationID"
        params={{ automationID: item.automationID }}
        aria-label={ariaLabel}
        title={ariaLabel}
        className={btnClass}
      >
        <ExternalLink className="size-3.5" aria-hidden />
      </Link>
    );
  }
  if (item.kind === "file" && item.fileURL) {
    const resolvedHref = mediaHref(item.fileURL);
    if (!resolvedHref) return null;
    return (
      <a
        href={resolvedHref}
        target="_blank"
        rel="noreferrer"
        aria-label={ariaLabel}
        title={ariaLabel}
        className={btnClass}
      >
        <ExternalLink className="size-3.5" aria-hidden />
      </a>
    );
  }
  return null;
}

/** EntityContentTab renders the single-line 32px capsule filter bar and unified 6-source related content list. */
export function EntityContentTab({
  detail,
  scope,
  channels,
  detailCoverage,
  onSwitchToAllScope,
}: {
  detail: IdentityDetail;
  scope: EntityScope;
  channels?: readonly Channel[];
  detailCoverage?: IdentityDetailCoverage;
  onSwitchToAllScope: () => void;
}) {
  useLocale();
  const evidencePeek = useEvidencePeek();
  const [kind, setKind] = useState<EntityContentKind>("all");
  const [keyword, setKeyword] = useState("");
  const [debouncedKeyword, setDebouncedKeyword] = useState("");

  useEffect(() => {
    const trimmed = keyword.trim();
    if (!trimmed) {
      setDebouncedKeyword("");
      return;
    }
    const timer = window.setTimeout(() => setDebouncedKeyword(trimmed), 160);
    return () => window.clearTimeout(timer);
  }, [keyword]);

  const memberKey = resolveEntityMemberKey(detail, detail.identityURI, scope);

  const contentQuery = useInfiniteQuery({
    queryKey: entityKeys.contentInfinite(detail.identityURI, scope, kind, debouncedKeyword, memberKey),
    initialPageParam: undefined as string | undefined,
    queryFn: ({ pageParam }) =>
      unwrap<IdentityContentResp>(
        client.GET("/api/v1/identities/content", {
          params: {
            query: {
              uri: detail.identityURI,
              ...compact({
                scope,
                kind,
                keyword: debouncedKeyword || undefined,
                after: pageParam,
                limit: 30,
              }),
            },
          },
        }),
      ),
    getNextPageParam: (lastPage) =>
      lastPage.hasMoreAfter && lastPage.afterCursor ? lastPage.afterCursor : undefined,
    retry: false,
  });

  const firstPage = contentQuery.data?.pages[0];
  const counts = firstPage?.counts;
  const items = contentQuery.data?.pages.flatMap((page) => page.items ?? []) ?? [];
  const unscopedCount = firstPage?.unscopedCount ?? 0;
  const currentKindCount = kind === "all" ? (counts?.all ?? 0) : (counts?.[kind] ?? 0);
  const isMultiAccount = (detail.person?.accounts.length ?? 0) >= 2;

  const accountChannelLabel = (accountURI: string) => {
    const acc = detail.person?.accounts.find((a) => a.identityURI === accountURI);
    if (!acc) return "";
    const ch = channels?.find((c) => c.id === acc.channelID);
    return ch ? channelLabel(ch) : acc.channelID;
  };

  const buckets: Array<{ kind: IdentityContentItem["kind"]; label: string; count: number }> = [
    { kind: "document", label: entitiesText.contentKindDocument, count: counts?.document ?? 0 },
    { kind: "table_row", label: entitiesText.contentKindTableRow, count: counts?.table_row ?? 0 },
    { kind: "chat", label: entitiesText.contentKindChat, count: counts?.chat ?? 0 },
    { kind: "run", label: entitiesText.contentKindRun, count: counts?.run ?? 0 },
    {
      kind: "automation",
      label: entitiesText.contentKindAutomation,
      count: counts?.automation ?? 0,
    },
    { kind: "file", label: entitiesText.contentKindFile, count: counts?.file ?? 0 },
  ];

  const rawContentCoverage = mergeCoverages(detailCoverage, firstPage?.coverage);
  const contentCoverage = rawContentCoverage
    ? {
        ...rawContentCoverage,
        unbackedChannels: kind === "file" ? rawContentCoverage.unbackedChannels : undefined,
      }
    : undefined;

  return (
    <div role="tabpanel" aria-labelledby="tab-content" className="mt-5 space-y-3">
      <div className="flex flex-col gap-2 sm:flex-row sm:flex-nowrap sm:items-center sm:justify-between">
        <div
          role="group"
          aria-label={entitiesText.contentFilterAria}
          className="flex min-w-0 flex-nowrap items-center gap-1 overflow-x-auto pb-0.5 sm:pb-0"
        >
          <button
            type="button"
            onClick={() => setKind("all")}
            aria-pressed={kind === "all"}
            className={cn(
              "inline-flex h-8 shrink-0 items-center gap-1.5 rounded-pill px-2.5 text-xs whitespace-nowrap transition-colors",
              kind === "all"
                ? "bg-foreground font-medium text-background"
                : "border border-border bg-card text-muted-foreground hover:bg-hover hover:text-foreground",
            )}
          >
            <span>{entitiesText.contentKindAll}</span>
            <span className="font-mono text-[11px] opacity-75 tabular">{counts?.all ?? 0}</span>
          </button>
          {buckets.map((bucket) => {
            const active = kind === bucket.kind;
            return (
              <button
                key={bucket.kind}
                type="button"
                onClick={() => setKind(active ? "all" : bucket.kind)}
                aria-pressed={active}
                className={cn(
                  "inline-flex h-8 shrink-0 items-center gap-1.5 rounded-pill px-2.5 text-xs whitespace-nowrap transition-colors",
                  active
                    ? "bg-foreground font-medium text-background"
                    : "border border-border bg-card text-muted-foreground hover:bg-hover hover:text-foreground",
                )}
              >
                <span>{bucket.label}</span>
                <span className="font-mono text-[11px] opacity-75 tabular">{bucket.count}</span>
              </button>
            );
          })}
        </div>

        <div className="relative w-full shrink-0 sm:w-52">
          <Search
            className="pointer-events-none absolute top-1/2 left-2.5 size-3.5 -translate-y-1/2 text-muted-foreground"
            aria-hidden
          />
          <input
            value={keyword}
            onChange={(e) => setKeyword(e.target.value)}
            aria-label={entitiesText.searchContentPlaceholder}
            placeholder={entitiesText.searchContentPlaceholder}
            className="h-8 w-full rounded-control border border-input bg-background pr-7 pl-8 text-xs outline-none focus:border-ring"
          />
          {keyword && (
            <button
              type="button"
              onClick={() => {
                setKeyword("");
                setDebouncedKeyword("");
              }}
              aria-label={entitiesText.clearSearch}
              className="absolute top-1/2 right-2 -translate-y-1/2 rounded p-0.5 text-muted-foreground hover:text-foreground"
            >
              <X className="size-3" aria-hidden />
            </button>
          )}
        </div>
      </div>

      {scope === "account" && isMultiAccount && unscopedCount > currentKindCount && (
        <div
          data-unscoped-content-hint=""
          className="flex items-center justify-between gap-2 rounded-control border border-border-subtle bg-muted/30 px-3 py-1.5 text-xs text-muted-foreground"
        >
          <span>{formatMessage(entitiesText.unscopedContentHint, { count: unscopedCount })}</span>
          <button
            type="button"
            onClick={onSwitchToAllScope}
            className="font-medium text-foreground underline underline-offset-2"
          >
            {entitiesText.switchToAllAccounts}
          </button>
        </div>
      )}

      <CoverageNotice
        coverage={contentCoverage}
        channels={channels}
        context="content"
        excludeChannelIDs={archivedCoverageExclusions(detail)}
        fallbackNames={buildChannelFallbackNames(detail)}
      />

      {contentQuery.isPending ? (
        <div className="space-y-2">
          <Skeleton className="h-16" />
          <Skeleton className="h-16" />
        </div>
      ) : contentQuery.error ? (
        <LoadError
          resource="entity"
          error={contentQuery.error}
          onRetry={() => void contentQuery.refetch()}
        />
      ) : items.length === 0 ? (
        <div className="rounded-card border border-border-subtle bg-card p-10 text-center text-xs text-muted-foreground">
          {entitiesText.noRelatedContent}
        </div>
      ) : (
        <div className="overflow-hidden rounded-card border border-border bg-card">
          <div className="divide-y divide-border-subtle">
            {items.map((item) => {
              const meta = contentBucketMeta(item.kind);
              const sizeStr = formatFileSize(item.fileSize);
              const viaLabels = isMultiAccount
                ? Array.from(new Set(item.viaAccountURIs.map(accountChannelLabel).filter(Boolean)))
                : [];
              const selectPills = (item.previewFields ?? []).filter(
                (pf) => (pf.kind === "select" || pf.kind === "multiSelect") && pf.value,
              );
              const otherFields = (item.previewFields ?? []).filter(
                (pf) => pf.kind !== "select" && pf.kind !== "multiSelect",
              );

              const displayTitle = formatEntityContentText(item.title);
              const displaySubtitle = formatEntityContentText(item.subtitle);
              const displaySummary = formatEntityContentText(item.summary);

              return (
                <div
                  key={`${item.kind}:${item.resourceKey}`}
                  data-content-item=""
                  className="flex flex-wrap items-start justify-between gap-3 px-4 py-3 transition-colors hover:bg-hover/50"
                >
                  <div className="min-w-0 flex-1 space-y-1">
                    <div className="flex flex-wrap items-center gap-1.5">
                      <span className="inline-flex items-center gap-1 rounded bg-muted px-1.5 py-0.5 text-[10px] font-medium text-muted-foreground">
                        {meta.icon}
                        <span>{meta.label}</span>
                      </span>
                      <span className="text-[13px] font-medium text-foreground">{displayTitle}</span>
                      {selectPills.map((pf) => {
                        const vals = Array.isArray(pf.value) ? pf.value : [pf.value];
                        return vals.map((val) => {
                          const label = String(val);
                          const colorIdx = resolveOptionColorIndex(
                            { id: label, color: pf.optionColor },
                            0,
                          );
                          return (
                            <span
                              key={`${pf.name}:${label}`}
                              className={cn(
                                "rounded-chip px-1.5 py-0.5 text-[10px] font-medium",
                                optionClasses[colorIdx],
                              )}
                            >
                              {label}
                            </span>
                          );
                        });
                      })}
                      {viaLabels.map((vl) => (
                        <span
                          key={vl}
                          className="rounded border border-border-subtle px-1.5 py-0.5 text-[10px] text-muted-foreground"
                        >
                          {vl}
                        </span>
                      ))}
                    </div>

                    {(displaySubtitle || item.path || sizeStr) && (
                      <div className="text-[11px] text-muted-foreground">
                        {[displaySubtitle, item.path, sizeStr].filter(Boolean).join(" · ")}
                      </div>
                    )}

                    {displaySummary && (
                      <p className="line-clamp-2 text-xs leading-relaxed text-muted-foreground">
                        {displaySummary}
                      </p>
                    )}

                    {(item.fieldNames?.length || otherFields.length > 0) && (
                      <div className="flex flex-wrap items-center gap-x-4 gap-y-1 pt-0.5 text-[11px] text-muted-foreground">
                        {item.fieldNames && item.fieldNames.length > 0 && (
                          <span>
                            {entitiesText.fieldsLabel}:{" "}
                            <span className="font-medium text-foreground">
                              {item.fieldNames.join(", ")}
                            </span>
                          </span>
                        )}
                        {otherFields.map((pf) => (
                          <span key={pf.name}>
                            {pf.name}:{" "}
                            <span className="text-foreground">{previewFieldValue(pf)}</span>
                          </span>
                        ))}
                      </div>
                    )}
                  </div>

                  <div className="flex shrink-0 items-center gap-2 text-[11px] text-muted-foreground">
                    {item.updatedAt && (
                      <span className="tabular">
                        <Timestamp value={item.updatedAt} />
                      </span>
                    )}
                    {item.sourceMessageURI && (
                      <button
                        type="button"
                        data-open-evidence=""
                        onClick={() => {
                          if (evidencePeek.available) {
                            evidencePeek.openEvidence(item.sourceMessageURI!);
                          }
                        }}
                        className="inline-flex h-6 items-center gap-1 rounded-control border border-border bg-background px-2 text-[11px] font-medium text-foreground transition-colors hover:bg-hover"
                      >
                        <MessageSquare className="size-3 text-muted-foreground" aria-hidden />
                        <span>{entitiesText.viewOriginalMessage}</span>
                      </button>
                    )}
                    {renderContentOpenAction(item)}
                  </div>
                </div>
              );
            })}
          </div>

          {contentQuery.hasNextPage && (
            <div className="border-t border-border-subtle px-4 py-2.5 text-center">
              <button
                type="button"
                disabled={contentQuery.isFetchingNextPage}
                onClick={() => void contentQuery.fetchNextPage()}
                className="inline-flex h-7 items-center rounded-control border border-border bg-background px-3 text-xs font-medium text-foreground transition-colors hover:bg-hover disabled:opacity-50"
              >
                {entitiesText.loadMoreContent}
              </button>
            </div>
          )}
        </div>
      )}
    </div>
  );
}
