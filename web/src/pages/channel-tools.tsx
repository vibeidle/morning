import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useParams, useSearch } from "@tanstack/react-router";
import { Copy, Play, Wrench } from "lucide-react";
import { useState } from "react";
import { toast } from "sonner";
import { channelPlatformActions } from "@/components/channel/channel-platform-actions";
import { ChannelToolsList } from "@/components/channel/channel-tools-list";
import { useChannelWorkspace } from "@/components/channel/channel-workspace";
import { TechInfo } from "@/components/common";
import { FunctionInput, objectInputErrors, type InputProblem, type InputSchema } from "@/components/function-input";
import { PageHeader, type BreadcrumbSegment } from "@/components/layout/page";
import { Button } from "@/components/ui/button";
import { Badge, Code, EmptyState, LoadError, Skeleton, Spinner } from "@/components/ui/display";
import { client, errorMessage, jsonObject, parseJSONObject, unwrap, type Schemas } from "@/lib/api";
import { canWriteChannel, useSession } from "@/lib/auth";
import {
  channelKeys,
  channelLabel,
  isChannelDeleteGuarded,
  readChannel,
  useChannelDeleteGuard,
  useChannelsLive,
  useChannelTraits,
} from "@/lib/channels";
import { copyTextToClipboard } from "@/lib/clipboard";
import { prettyJSON } from "@/lib/utils";
import { channelsText } from "@/locales/channels";
import { liveCopy } from "@/locales/operations-copy";
import { useLocale } from "@/locales/runtime";
import { shared } from "@/locales/shared";

type ChannelTool = Schemas["http.ChannelToolSpecResp"];

async function copyText(value: string) {
  try {
    await copyTextToClipboard(value);
    toast.success(liveCopy(() => channelsText.copied));
  } catch {
    toast.error(liveCopy(() => shared.copyFailed));
  }
}

function ToolRunner({ channelID, tool, canWrite, online }: { channelID: string; tool: ChannelTool; canWrite: boolean; online: boolean }) {
  useLocale();
  const [params, setParams] = useState("{}");
  const [invalidFields, setInvalidFields] = useState<Record<string, InputProblem>>({});
  const [result, setResult] = useState<{ data: unknown; callID?: string }>();

  const schema = tool.inputSchema as InputSchema | undefined;
  const inputSchema = schema && (Object.keys(schema.properties ?? {}).length || schema.additionalProperties === true || typeof schema.additionalProperties === "object")
    ? schema : undefined;
  const validation = inputSchema ? objectInputErrors(inputSchema, params) : {};
  const isStreamingOnly = tool.name === "sync.pull";
  const writeBlocked = !tool.readOnly && !canWrite;
  const blocked = !online || isStreamingOnly || writeBlocked || Object.keys(validation).length > 0 || Object.keys(invalidFields).length > 0;

  const exec = useMutation({
    mutationFn: async () => {
      const parsed = inputSchema ? parseJSONObject(params, () => channelsText.arguments) : {};
      const res = await client.POST("/api/v1/channels/{channelID}/call", {
        params: { path: { channelID } },
        body: { name: tool.name!, arguments: jsonObject(parsed), stream: false },
      });
      const callID = res.response.headers.get("X-Call-ID") ?? undefined;
      const data = await unwrap(Promise.resolve(res));
      return { data, callID };
    },
    onSuccess: (r) => setResult(r),
    onError: (e) => toast.error(liveCopy(() => errorMessage(e))),
  });

  return (
    <div className="grid max-w-4xl gap-4">
      <div className="grid gap-1.5">
        <div className="flex flex-wrap items-center gap-2">
          <h2 className="font-mono text-base font-semibold text-foreground">{tool.name}</h2>
          <Badge>{tool.readOnly ? channelsText.readOnly : channelsText.writable}</Badge>
        </div>
        {tool.description && (
          <p data-locale-data className="text-sm text-muted-foreground">{tool.description}</p>
        )}
        <p className="text-xs text-muted-foreground">{channelsText.runsOnceAFailureIsNotRetried}</p>
      </div>

      {writeBlocked && (
        <p role="status" className="rounded-md border border-warning/40 bg-warning/10 px-3 py-2 text-xs text-foreground">
          {channelsText.writeToolRequiresWritePermission}
        </p>
      )}

      {isStreamingOnly && (
        <p role="status" className="rounded-md border bg-muted/40 px-3 py-2 text-xs text-muted-foreground">
          {channelsText.streamingCallsOnly}
        </p>
      )}

      <div className="rounded-card border bg-card p-4">
        <div className="grid gap-4">
          {inputSchema ? (
            <FunctionInput
              schema={inputSchema}
              text={params}
              onChange={setParams}
              errors={validation}
              invalid={(path, error) => {
                setInvalidFields((prev) => {
                  const next = { ...prev };
                  if (error) next[path] = error;
                  else delete next[path];
                  return next;
                });
              }}
            />
          ) : (
            <p className="text-sm text-muted-foreground">{channelsText.noParametersRequired}</p>
          )}
          <div className="flex flex-wrap items-center justify-between gap-2 border-t pt-3">
            <p className="text-xs text-muted-foreground">{channelsText.argumentsAndResultsAreRecorded}</p>
            <Button disabled={exec.isPending || blocked} onClick={() => exec.mutate()}>
              {exec.isPending ? <Spinner className="size-4" /> : <Play className="size-3.5" aria-hidden />}
              {isStreamingOnly ? channelsText.streamingCallsOnly : channelsText.run}
            </Button>
          </div>
        </div>
      </div>

      {result !== undefined && (
        <div className="grid gap-2">
          <div className="flex items-center justify-between gap-2">
            <span className="text-xs font-medium text-muted-foreground">{channelsText.result}</span>
            <Button type="button" variant="ghost" size="sm" onClick={() => copyText(prettyJSON(result.data))}>
              <Copy className="size-3.5" aria-hidden />
              {channelsText.copy}
            </Button>
          </div>
          <Code>{prettyJSON(result.data)}</Code>
          {result.callID && <TechInfo items={[[channelsText.callId, result.callID]]} />}
        </div>
      )}
    </div>
  );
}

/** ChannelToolsPage renders the Channel's tools workspace with a 2nd-level tool list and inline runner canvas. */
export default function ChannelToolsPage() {
  useLocale();
  const { user, isAdmin } = useSession();
  const params = useParams({ strict: false });
  const search = useSearch({ strict: false }) as { tool?: string };
  const channelID = typeof params.channelID === "string" ? params.channelID : "";
  const workspace = useChannelWorkspace();
  const queryClient = useQueryClient();
  const channelDeleteGuarded = useChannelDeleteGuard(channelID) !== null;

  useChannelsLive();

  const standaloneChannel = useQuery({
    queryKey: channelKeys.detail(channelID),
    enabled: !workspace && Boolean(channelID) && !channelDeleteGuarded,
    queryFn: ({ client: qc }) => readChannel(qc, channelID),
    refetchInterval: (q) => {
      if (isChannelDeleteGuarded(queryClient, channelID)) return false;
      return q.state.data?.remote || q.state.data?.messageBackup?.status === "syncing" ? 5000 : false;
    },
  });
  const channelQuery = workspace?.channelQuery ?? standaloneChannel;
  const c = workspace ? workspace.channel : standaloneChannel.data;
  const standaloneTraits = useChannelTraits(workspace ? undefined : c, { includeOffline: true });
  const toolsQuery = workspace ? workspace.toolsQuery : standaloneTraits.toolsQuery;

  if (channelQuery.error) {
    return (
      <div className="p-4 docked:p-6">
        <PageHeader title={channelsText.tools} />
        <LoadError resource="channel" error={channelQuery.error} onRetry={() => void channelQuery.refetch()} />
      </div>
    );
  }
  if (!c) {
    return (
      <div className="p-4 docked:p-6">
        <PageHeader title={channelsText.tools} />
        <Skeleton className="h-48" />
      </div>
    );
  }

  const items = toolsQuery.data?.items ?? [];
  const effectiveOnline = Boolean(c.online && toolsQuery.data?.online !== false);
  const selectedTool = search.tool ? items.find((item) => item.name === search.tool) : undefined;
  const canWrite = canWriteChannel(user, c.id);
  const subnavDocked = workspace?.subnavDocked ?? true;

  const crumbs: BreadcrumbSegment[] = [
    { label: channelLabel(c, channelsText.channels), link: workspace?.lastViewLink ?? { to: "/channels/$channelID", params: { channelID: c.id } } },
    ...(selectedTool?.name
      ? [{ label: channelsText.tools, link: { to: "/channels/$channelID/tools" as const, params: { channelID: c.id }, search: {} } }]
      : []),
  ];

  return (
    <div className="flex min-h-0 flex-1 flex-col">
      <PageHeader
        title={selectedTool?.name ?? channelsText.tools}
        crumbs={crumbs}
        more={channelPlatformActions(c.id, "tools", { isAdmin })}
      />

      <div className="mx-auto grid w-full min-w-0 max-w-6xl content-start gap-4 px-4 py-4 docked:px-6 docked:py-5">
        {toolsQuery.isPending ? (
          <Skeleton className="h-32" />
        ) : toolsQuery.error ? (
          <LoadError resource="tools" error={toolsQuery.error} onRetry={() => void toolsQuery.refetch()} />
        ) : !items.length ? (
          !effectiveOnline ? (
            <EmptyState title={channelsText.channelOffline} description={channelsText.toolsShowWhileTheAccountIsOnline} />
          ) : (
            <EmptyState
              title={toolsQuery.data?.toolsError ? channelsText.invalidToolDeclaration : channelsText.thisAccountHasNoAvailableTools}
              description={toolsQuery.data?.toolsError}
            />
          )
        ) : (
          <>
            {!effectiveOnline && (
              <div role="status" className="flex flex-wrap items-center gap-2 rounded-md border bg-muted/40 px-3 py-2 text-xs text-muted-foreground">
                <Badge tone="neutral">{channelsText.channelOffline}</Badge>
                <span>{channelsText.offlineSnapshotHint}</span>
              </div>
            )}
            {selectedTool ? (
              <ToolRunner key={selectedTool.name} channelID={c.id} tool={selectedTool} canWrite={canWrite} online={effectiveOnline} />
            ) : !subnavDocked || !workspace ? (
              <ChannelToolsList
                channelID={c.id}
                online={effectiveOnline}
                tools={items}
                toolsError={toolsQuery.data?.toolsError}
                isPending={false}
                onRetry={() => void toolsQuery.refetch()}
                variant="canvas"
              />
            ) : (
              <EmptyState
                icon={<Wrench />}
                title={channelsText.selectToolToRun}
                description={channelsText.selectToolDescription}
              />
            )}
          </>
        )}
      </div>
    </div>
  );
}
