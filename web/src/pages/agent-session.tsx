import { useQuery } from "@tanstack/react-query";
import { getRouteApi, Link, useLocation, useRouter } from "@tanstack/react-router";
import { Bot, ChevronDown, Cpu, MessageSquare, Wrench } from "lucide-react";
import { useState } from "react";
import { LoadMore, StatusBadge, TechInfo } from "@/components/common";
import { Page, PageHeader } from "@/components/layout/app-layout";
import { ObjectList, ObjectRow, duplicateTitles } from "@/components/object-list";
import { Button } from "@/components/ui/button";
import { Badge, Code, EmptyState, KeyValue, LoadError, Skeleton } from "@/components/ui/display";
import { client, unwrap, type AgentEntry, type AgentSession, type Page as ListPage, type Schemas } from "@/lib/api";
import { useCursorList, useNewestList } from "@/lib/query";
import { cn, formatDateTime, formatDuration, formatRelative, prettyJSON } from "@/lib/utils";
import { agentSessionText } from "@/locales/agent-session";
import { automationsText } from "@/locales/automations";
import { formatMessage } from "@/locales/format-message";
import { runsText } from "@/locales/runs";
import { useLocale } from "@/locales/runtime";
import { shared } from "@/locales/shared";

const agentSessionRoute = getRouteApi("/app/agent-sessions/$agentSessionID");

function kindMeta(entry: AgentEntry): { icon: typeof Bot; label: string } {
  if (entry.toolID || entry.role === "tool" || entry.kind === "tool") return { icon: Wrench, label: shared.toolCall };
  if (entry.role === "assistant" || entry.kind === "model") return { icon: Cpu, label: shared.modelEntry };
  if (entry.compaction || entry.kind === "compaction") return { icon: Bot, label: agentSessionText.contextCompaction };
  if (entry.role === "user" || entry.kind === "input") return { icon: MessageSquare, label: agentSessionText.input };
  return { icon: Bot, label: entry.kind === "notice" ? shared.notice : agentSessionText.entry };
}

type AgentMessage = Schemas["http.AgentMessageResp"];
type AgentPart = Schemas["http.AgentPartResp"];

/** previewOf is the one-line summary of an entry: public text first, otherwise tool calls or the summary. */
function previewOf(entry: AgentEntry): string {
  if (entry.summary) return entry.summary;
  const parts = (entry.content ?? []).flatMap((m) => m.parts);
  const text = parts
    .filter((p) => p.type === "text")
    .map((p) => p.text ?? "")
    .join("");
  if (text) return text;
  const count = parts.filter((part) => part.type === "tool_call" && part.toolCall).length;
  return count ? shared.toolCalls(count) : "";
}

function usageSummary(usage: AgentEntry["usage"]): string {
  if (!usage) return "";
  const cached = usage.cacheRead ? formatMessage(agentSessionText.cacheUsage, { count: usage.cacheRead }) : "";
  const reasoning = usage.reasoning ? formatMessage(agentSessionText.reasoningUsage, { count: usage.reasoning }) : "";
  return formatMessage(agentSessionText.tokenUsage, {
    input: usage.input ?? 0,
    output: usage.output ?? 0,
    cached,
    reasoning,
  });
}

const roleLabels: Record<string, string> = {
  get user() {
    return agentSessionText.user;
  },
  get assistant() {
    return agentSessionText.model;
  },
  get tool() {
    return agentSessionText.toolResult;
  },
  get host() {
    return agentSessionText.hostValidationFeedback;
  },
};

/** PartView renders one content block; reasoning is internal and stays collapsed. */
function PartView({ part }: { part: AgentPart }) {
  switch (part.type) {
    case "text":
      return <div className="text-sm whitespace-pre-wrap wrap-anywhere">{part.text}</div>;
    case "media":
      return (
        <div className="text-xs text-muted-foreground">
          {agentSessionText.attachment} {part.media?.name || part.media?.type} ·{" "}
          <span className="font-mono">{part.media?.url}</span>
          {part.unread && <span className="block text-warning">{part.unread}</span>}
        </div>
      );
    case "tool_call":
      return part.toolCall ? (
        <div className="grid gap-1">
          <div className="text-xs font-medium">{shared.toolCall}</div>
          <Code className="border-0 bg-muted">
            {part.toolCall.kind === "custom" ? (part.toolCall.input ?? "") : prettyJSON(part.toolCall.arguments)}
          </Code>
          <TechInfo
            items={[
              [shared.functionName, part.toolCall.name],
              [shared.callID, part.toolCall.id],
            ]}
          />
        </div>
      ) : (
        <div className="text-xs text-muted-foreground">{agentSessionText.incompleteToolCallWillNotRun}</div>
      );
    default:
      return (
        <details>
          <summary className="cursor-pointer text-xs text-muted-foreground">
            {agentSessionText.reasoning}
            {part.text ? "" : agentSessionText.encryptedReplayedOnlyToTheSameModel}
          </summary>
          {part.text && (
            <div className="mt-1 text-xs whitespace-pre-wrap text-muted-foreground wrap-anywhere">{part.text}</div>
          )}
        </details>
      );
  }
}

/** MessageList renders neutral messages with borderless left accent lines (<=1 border nesting). */
function MessageList({ messages, truncated }: { messages: AgentMessage[]; truncated?: number[] }) {
  return (
    <ol className="grid min-w-0 gap-3 border-l-2 border-border pl-3">
      {messages.map((m, i) => (
        <li key={i} className="grid min-w-0 gap-1.5">
          <div className="flex flex-wrap items-center gap-2 text-xs text-muted-foreground">
            <Badge tone="neutral" className="font-normal">
              {roleLabels[m.role ?? ""] ?? m.role}
            </Badge>
            {m.toolName && (
              <TechInfo
                items={[
                  [shared.functionName, m.toolName],
                  [shared.callID, m.toolCallID],
                ]}
              />
            )}
            {m.isError && <Badge tone="warning">{agentSessionText.unfinished}</Badge>}
            {truncated?.includes(i) && <Badge tone="warning">{agentSessionText.truncated}</Badge>}
            {m.origin && <span className="font-mono">{`${m.origin.providerID}/${m.origin.model}`}</span>}
          </div>
          {m.parts.map((p, j) => (
            <PartView key={j} part={p} />
          ))}
        </li>
      ))}
    </ol>
  );
}

function EntryRow({ entry: summary }: { entry: AgentEntry }) {
  const [open, setOpen] = useState(false);
  const detail = useQuery({
    queryKey: ["agententry", summary.id],
    enabled: open && !!summary.id,
    staleTime: 0,
    queryFn: () =>
      unwrap<AgentEntry>(client.GET("/api/v1/agententries/{entryID}", { params: { path: { entryID: summary.id! } } })),
    refetchInterval: (q) =>
      open && (q.state.data?.status === "running" || q.state.data?.execution?.status === "running") ? 3000 : false,
  });
  const entry = open ? (detail.data ?? summary) : summary;
  const { icon: Icon, label } = kindMeta(entry);
  const text = previewOf(entry);
  const usage = usageSummary(entry.usage);
  const execution = entry.execution;

  return (
    <li className="min-w-0">
      <button
        type="button"
        onClick={() => setOpen((v) => !v)}
        aria-expanded={open}
        className="flex w-full min-w-0 items-center gap-3 px-4 py-3 text-left transition-colors hover:bg-hover"
      >
        <span className="flex size-7 shrink-0 items-center justify-center rounded-control bg-muted text-muted-foreground">
          <Icon className="size-4" aria-hidden />
        </span>
        <span className="min-w-0 flex-1">
          <span className="flex flex-wrap items-center gap-2 text-sm font-medium">
            <span className="tabular text-xs text-muted-foreground">#{entry.seq}</span>
            <span>{label}</span>
            {entry.status && <StatusBadge status={entry.status} className="whitespace-nowrap" />}
            {execution?.status && <StatusBadge status={execution.status} className="whitespace-nowrap" />}
          </span>
          {!open && text && (
            <span className="mt-0.5 block truncate text-xs text-muted-foreground">{text.slice(0, 200)}</span>
          )}
        </span>
        <span className="hidden shrink-0 text-right text-xs text-muted-foreground tabular whitespace-nowrap sm:block">
          {formatDateTime(entry.startedAt, true)}
          {entry.finishedAt && <span className="block">{formatDuration(entry.startedAt, entry.finishedAt)}</span>}
        </span>
        <ChevronDown
          className={cn("size-4 shrink-0 text-muted-foreground transition-transform duration-150", open && "rotate-180")}
          aria-hidden
        />
      </button>

      {open && (
        <div className="grid min-w-0 gap-3 px-4 pb-4 pt-1">
          {detail.error ? (
            <LoadError resource="agentEntry" error={detail.error} onRetry={() => detail.refetch()} />
          ) : detail.isPending ? (
            <Skeleton className="h-24" />
          ) : (
            <div className="grid min-w-0 gap-3 border-l-2 border-border pl-4">
              {(entry.providerID || usage) && (
                <div className="flex flex-wrap items-center gap-x-4 gap-y-1 text-xs text-muted-foreground">
                  {entry.providerID && (
                    <span>
                      {agentSessionText.provider}: {entry.providerID}
                      {entry.reportedModel ? ` · ${entry.reportedModel}` : ""}
                    </span>
                  )}
                  {usage && (
                    <span className="inline-flex items-center gap-1 tabular">
                      <span>{agentSessionText.usage}:</span>
                      <span>{usage}</span>
                    </span>
                  )}
                </div>
              )}
              {entry.error && (
                <div className="rounded-control bg-destructive-soft px-3 py-2 text-sm text-destructive wrap-anywhere">
                  {entry.error}
                </div>
              )}
              {execution?.error && (
                <div className="rounded-control bg-destructive-soft px-3 py-2 text-sm text-destructive wrap-anywhere">
                  {execution.error}
                </div>
              )}
              {!!execution?.limitations?.length && (
                <div className="text-sm">
                  <div className="mb-1 text-xs font-medium text-muted-foreground">{agentSessionText.limitations}</div>
                  <ul className="list-disc pl-5">
                    {execution.limitations.map((l) => (
                      <li key={l}>{l}</li>
                    ))}
                  </ul>
                </div>
              )}
              {!!entry.content?.length && (
                <div className="grid gap-1.5">
                  <div className="text-xs font-medium text-muted-foreground">{agentSessionText.content}</div>
                  <MessageList messages={entry.content} />
                </div>
              )}
              {entry.summary && (
                <div className="grid gap-1">
                  <div className="text-xs font-medium text-muted-foreground">{agentSessionText.summary}</div>
                  <Code className="border-0 bg-muted">{entry.summary}</Code>
                </div>
              )}
              {!!entry.modelContent?.length && (
                <details>
                  <summary className="cursor-pointer text-xs font-medium text-muted-foreground">
                    {agentSessionText.toolResultSentToTheModel}
                  </summary>
                  <div className="mt-1.5">
                    <MessageList messages={entry.modelContent} />
                  </div>
                </details>
              )}
              {entry.compaction && <Code className="border-0 bg-muted">{prettyJSON(entry.compaction)}</Code>}
              <TechInfo
                items={[
                  [agentSessionText.entryId, entry.id],
                  [shared.entryKind, entry.kind],
                  [shared.entryRole, entry.role],
                  [shared.modelID, entry.modelID],
                  [agentSessionText.input, entry.inputEntryID],
                  [shared.callID, entry.providerCallID],
                  [shared.functionName, entry.toolID],
                  [agentSessionText.toolArguments, prettyJSON(entry.invocation)],
                  [agentSessionText.runSettings, prettyJSON(execution?.config)],
                  [agentSessionText.responseMetadataIncludingRawUsage, prettyJSON(entry.metadata)],
                ]}
              />
              {entry.request && (
                <details>
                  <summary className="cursor-pointer text-xs font-medium text-muted-foreground">
                    {agentSessionText.actualModelRequest}
                    {entry.request.messages.length} {agentSessionText.messages}
                  </summary>
                  <div className="mt-1.5 grid gap-2">
                    <MessageList messages={entry.request.messages} truncated={entry.request.truncated} />
                    <TechInfo items={[[agentSessionText.protocolParameters, prettyJSON(entry.request.parameters)]]} />
                  </div>
                </details>
              )}
            </div>
          )}
        </div>
      )}
    </li>
  );
}

function recordTitle(createdAt?: string, parent?: string) {
  const relative = formatRelative(createdAt);
  return parent || (relative ? shared.recordAt(relative) : shared.agentRecord);
}

export function AgentSessionsPage() {
  useLocale();
  const list = useNewestList<AgentSession>(["agentsessions"], (before) =>
    unwrap<ListPage<AgentSession>>(client.GET("/api/v1/agentsessions", { params: { query: { before, limit: 50 } } })),
  );
  const titles = list.items.map((session) => recordTitle(session.createdAt));
  const duplicates = duplicateTitles(titles);
  const crumbs = [
    { label: automationsText.automations, link: { to: "/automations" as const } },
    { label: runsText.runs, link: { to: "/runs" as const } },
  ];

  return (
    <Page className="gap-4">
      <PageHeader
        title={agentSessionText.agentRecords}
        crumbs={crumbs}
        help={<p>{agentSessionText.openAnEntryToInspect}</p>}
      />
      {list.error ? (
        <LoadError resource="agentSessions" error={list.error} onRetry={list.retry} />
      ) : list.isPending ? (
        <Skeleton className="h-36" />
      ) : !list.items.length ? (
        <EmptyState
          icon={<Bot />}
          title={agentSessionText.noAgentRecordsYet}
          description={agentSessionText.useTheAssistantOrRun}
        />
      ) : (
        <ObjectList>
          {list.items.map((session, index) => (
            <ObjectRow
              key={session.id}
              icon={<Bot />}
              title={
                <Link to="/agent-sessions/$agentSessionID" params={{ agentSessionID: session.id! }}>
                  {titles[index]}
                </Link>
              }
              description={`${shared.entries} ${session.lastSeq ?? 0} · ${formatRelative(session.updatedAt || session.createdAt)}`}
              suffix={duplicates.has(titles[index]) ? session.id?.slice(-6) : undefined}
            />
          ))}
        </ObjectList>
      )}
      <LoadMore
        hasNextPage={list.hasNextPage}
        isFetchingNextPage={list.isFetchingNextPage}
        fetchNextPage={list.fetchNextPage}
        count={list.items.length}
      />
    </Page>
  );
}

/** AgentSessionPage shows the oldest entries first under the unified Automations / Runs breadcrumb hierarchy. */
export default function AgentSessionPage() {
  useLocale();
  const { agentSessionID } = agentSessionRoute.useParams();
  const { inputEntryID } = agentSessionRoute.useSearch();
  const router = useRouter();
  const runTitle = useLocation({ select: (location) => location.state.recordTitle });
  const navigate = agentSessionRoute.useNavigate();
  const goBack = () => (router.history.canGoBack() ? router.history.back() : void navigate({ to: "/agent-sessions" }));

  const session = useQuery({
    queryKey: ["agentsession", agentSessionID],
    queryFn: () =>
      unwrap<AgentSession>(
        client.GET("/api/v1/agentsessions/{agentSessionID}", { params: { path: { agentSessionID } } }),
      ),
  });

  const entries = useCursorList<AgentEntry>(
    ["agententries", agentSessionID, inputEntryID],
    (after?: string) =>
      unwrap(
        client.GET("/api/v1/agentsessions/{agentSessionID}/entries", {
          params: { path: { agentSessionID }, query: { after, limit: 100, inputEntryID } },
        }),
      ),
    {
      enabled: session.isSuccess,
      refetchInterval: (query) =>
        query.state.data?.pages.some((page) =>
          page.items.some((entry) => entry.execution?.status === "running" || entry.status === "running"),
        )
          ? 3000
          : false,
    },
  );

  const crumbs = [
    { label: automationsText.automations, link: { to: "/automations" as const } },
    { label: runsText.runs, link: { to: "/runs" as const } },
    ...(runTitle
      ? [{ label: runTitle, onClick: goBack }]
      : [{ label: agentSessionText.agentRecords, link: { to: "/agent-sessions" as const } }]),
  ];

  if (!session.isSuccess) {
    return (
      <Page className="gap-4">
        <PageHeader title={shared.agentRecord} crumbs={crumbs} />
        {session.error ? (
          <LoadError resource="agentSessions" error={session.error} onRetry={() => session.refetch()} />
        ) : (
          <Skeleton className="h-16" />
        )}
      </Page>
    );
  }

  const pageTitle = runTitle ? shared.agentRecord : recordTitle(session.data.createdAt);

  return (
    <Page className="gap-4">
      <PageHeader title={pageTitle} crumbs={crumbs} help={<p>{agentSessionText.openAnEntryToInspect}</p>} />

      <div className="rounded-card border bg-card p-4">
        <KeyValue
          items={[
            [shared.entries, <span className="tabular">{session.data.lastSeq ?? 0}</span>],
            [agentSessionText.created, formatDateTime(session.data.createdAt)],
            [agentSessionText.updated, formatDateTime(session.data.updatedAt)],
          ]}
        />
        <TechInfo
          items={[
            [shared.recordID, session.data.id],
            [shared.compactionID, session.data.compactionID],
            [agentSessionText.inputEntryId, inputEntryID],
          ]}
        />
      </div>

      {inputEntryID && (
        <div className="flex flex-wrap items-center gap-2 text-sm">
          <Badge tone="primary">{agentSessionText.showingOneInput}</Badge>
          <Link
            to="/agent-sessions/$agentSessionID"
            params={{ agentSessionID }}
            state={{ recordTitle: runTitle }}
            className="text-primary underline-offset-4 hover:underline"
          >
            {agentSessionText.viewAll}
          </Link>
        </div>
      )}

      {entries.error ? (
        <LoadError resource="agentEntry" error={entries.error} onRetry={entries.retry} />
      ) : entries.isPending ? (
        <div className="grid gap-2">
          {Array.from({ length: 4 }, (_, i) => (
            <Skeleton key={i} className="h-14" />
          ))}
        </div>
      ) : entries.items.length === 0 ? (
        <EmptyState icon={<Bot />} title={agentSessionText.noEntriesYet} />
      ) : (
        <>
          <ol
            className="min-w-0 divide-y rounded-card border bg-card"
            aria-label={agentSessionText.agentEntriesInChronologicalOrder}
          >
            {entries.items.map((e: AgentEntry) => (
              <EntryRow key={e.id} entry={e} />
            ))}
          </ol>
          {entries.hasNextPage && (
            <div className="flex justify-center">
              <Button
                variant="outline"
                size="sm"
                disabled={entries.isFetchingNextPage}
                onClick={() => entries.fetchNextPage()}
              >
                {entries.isFetchingNextPage ? agentSessionText.loading : agentSessionText.loadLaterEntries}
              </Button>
            </div>
          )}
        </>
      )}
    </Page>
  );
}
