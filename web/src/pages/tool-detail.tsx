import { useMutation, useQuery } from "@tanstack/react-query";
import { Link, useNavigate, useParams } from "@tanstack/react-router";
import { AlertTriangle, ArrowUpRight, Copy, Pencil, Play, Puzzle, Server, Wrench } from "lucide-react";
import { useMemo, useState, type ReactNode } from "react";
import { toast } from "sonner";
import { CopyButton, StatusBadge } from "@/components/common";
import { FunctionInput, objectInputErrors, type InputProblem, type InputSchema } from "@/components/function-input";
import { PageHeader, type Action, type BreadcrumbSegment } from "@/components/layout/page";
import {
  SettingsEntityHeader,
  SettingsPageContent,
  SettingsPageShell,
} from "@/components/settings/settings-page-layout";
import { Button } from "@/components/ui/button";
import { Badge, Code, EmptyState, KeyValue, LoadError, Skeleton, Spinner } from "@/components/ui/display";
import { Field, FormAdvancedSection, FormSection, Textarea } from "@/components/ui/form";
import { ApiError, client, errorMessage, isPlainObject, jsonObject, parseJSONObject, unwrap, type Schemas } from "@/lib/api";
import { canWriteChannel, useCachedPrincipal } from "@/lib/auth";
import { channelKeys, channelLabel, channelToolsQuery, readChannel, useChannelsLive } from "@/lib/channels";
import { copyTextToClipboard } from "@/lib/clipboard";
import { effectiveMCPToolMode, isMCPMode, mcpServerDetailQuery } from "@/lib/mcp";
import { pluginListQuery } from "@/lib/plugins";
import { toolsListQuery } from "@/lib/tools-query";
import { cn, prettyJSON } from "@/lib/utils";
import { automationsText } from "@/locales/automations";
import { channelsText } from "@/locales/channels";
import { formatMessage } from "@/locales/format-message";
import { liveCopy } from "@/locales/operations-copy";
import { useLocale } from "@/locales/runtime";
import { shared } from "@/locales/shared";
import { toolsChinese, toolsEnglish } from "@/locales/tools";

const useText = () => useLocale() === "zh-Hans" ? toolsChinese : toolsEnglish;

type ToolCallOutcome = {
  ok: boolean;
  output?: string;
  errorMessage?: string;
  callID?: string;
};

type RunOutputState = ToolCallOutcome & {
  durationMs: number;
};

type ToolPlaygroundSpec = {
  title: string;
  id: string;
  description?: string;
  readOnly: boolean;
  stream?: boolean;
  offline?: boolean;
  streamingOnly?: boolean;
  writeBlocked?: boolean;
  adminBlocked?: boolean;
  rawInput?: boolean;
  inputSchema?: InputSchema;
  sourceBadge: ReactNode;
  extraBadges?: ReactNode;
  headerAction?: Action;
  crumbs: BreadcrumbSegment[];
  endpointLabel: string;
  httpConfig?: Record<string, unknown>;
  techItems: [string, string][];
  execute: (argsText: string, acceptsArgs: boolean) => Promise<ToolCallOutcome>;
};

function pluginToolCallName(pluginName: string, toolName: string): string {
  const prefix = `${pluginName}.`;
  return toolName.startsWith(prefix) ? toolName : `${prefix}${toolName}`;
}

function asInputSchema(raw: unknown): InputSchema | undefined {
  if (!raw || typeof raw !== "object" || Array.isArray(raw)) return undefined;
  return raw as InputSchema;
}

function schemaArgMode(schema: InputSchema | undefined): "none" | "json" | "form" {
  if (!schema) return "none";
  if (Object.keys(schema.properties ?? {}).length > 0) return "form";
  if (schema.additionalProperties === false) return "none";
  return "json";
}

function formatCallOutput(raw: string | undefined): string | undefined {
  if (!raw) return undefined;
  try {
    return prettyJSON(JSON.parse(raw));
  } catch {
    return raw;
  }
}

function extractFailureOutput(err: unknown): string | undefined {
  if (!(err instanceof ApiError) || err.data === undefined || err.data === null) return undefined;
  if (isPlainObject(err.data) && typeof err.data.output === "string") {
    return formatCallOutput(err.data.output);
  }
  const serialized = prettyJSON(err.data);
  return serialized || undefined;
}

async function runCatalogToolCall(name: string, args: unknown): Promise<ToolCallOutcome> {
  const res = await client.POST("/api/v1/call", {
    body: { name, args },
  });
  const callID = res.response.headers.get("X-Call-ID") ?? undefined;
  try {
    const data = await unwrap<Schemas["http.CallFunctionResp"]>(Promise.resolve(res));
    return { ok: true, output: formatCallOutput(data?.output), callID };
  } catch (err) {
    return {
      ok: false,
      errorMessage: errorMessage(err),
      output: extractFailureOutput(err),
      callID,
    };
  }
}

async function runChannelToolCall(channelID: string, name: string, args: Record<string, unknown>): Promise<ToolCallOutcome> {
  const res = await client.POST("/api/v1/channels/{channelID}/call", {
    params: { path: { channelID } },
    body: { name, arguments: jsonObject(args), stream: false },
  });
  const callID = res.response.headers.get("X-Call-ID") ?? undefined;
  try {
    const data = await unwrap<unknown>(Promise.resolve(res));
    const output =
      data === undefined || data === null || data === ""
        ? undefined
        : typeof data === "string"
          ? formatCallOutput(data)
          : prettyJSON(data);
    return { ok: true, output, callID };
  } catch (err) {
    return {
      ok: false,
      errorMessage: errorMessage(err),
      output: extractFailureOutput(err),
      callID,
    };
  }
}

function schemaSummaryText(schema: InputSchema | undefined, text: typeof toolsEnglish): string {
  const total = Object.keys(schema?.properties ?? {}).length;
  if (total === 0) {
    return schemaArgMode(schema) === "json" ? text.schemaOpenObjectSummary : text.schemaEmptySummary;
  }
  const required = schema?.required?.length ?? 0;
  return formatMessage(text.schemaSummary, { total, required });
}

function ToolPlaygroundView({ spec }: { spec: ToolPlaygroundSpec }) {
  const text = useText();
  const [mode, setMode] = useState<"form" | "json">("form");
  const [params, setParams] = useState(spec.rawInput ? "" : "{}");
  const [invalidFields, setInvalidFields] = useState<Record<string, InputProblem>>({});
  const [result, setResult] = useState<RunOutputState | undefined>();

  const argMode = spec.rawInput ? "raw" : schemaArgMode(spec.inputSchema);
  const acceptsArgs = argMode !== "none";
  const effectiveMode = argMode === "form" ? mode : argMode === "json" ? "json" : "none";

  const switchMode = (next: "form" | "json") => {
    if (next === mode) return;
    setMode(next);
    setInvalidFields({});
  };

  const validation = useMemo(() => {
    if (argMode === "raw" || argMode === "none") return {};
    if (spec.inputSchema) {
      return objectInputErrors(spec.inputSchema, params);
    }
    return {};
  }, [argMode, spec.inputSchema, params]);

  const hasInvalidArgs =
    Object.keys(validation).length > 0 ||
    (effectiveMode === "form" && Object.keys(invalidFields).length > 0);
  const disabledReason = spec.offline
    ? text.offlineRunNotice
    : spec.streamingOnly
      ? channelsText.streamingCallsOnly
      : spec.writeBlocked
        ? channelsText.writeToolRequiresWritePermission
        : spec.adminBlocked
          ? text.adminOnlyRunNotice
          : undefined;
  const runBlocked = Boolean(disabledReason) || hasInvalidArgs;

  const exec = useMutation({
    mutationFn: async () => {
      const started = performance.now();
      try {
        const outcome = await spec.execute(params, acceptsArgs);
        return {
          ...outcome,
          durationMs: Math.max(0, Math.round(performance.now() - started)),
        } satisfies RunOutputState;
      } catch (err) {
        return {
          ok: false,
          errorMessage: errorMessage(err),
          output: extractFailureOutput(err),
          durationMs: Math.max(0, Math.round(performance.now() - started)),
        } satisfies RunOutputState;
      }
    },
    onSuccess: (next) => {
      setResult(next);
      if (!next.ok && next.errorMessage) {
        toast.error(next.errorMessage);
      }
    },
  });

  const copyableOutput = result ? (result.output ?? (!result.ok ? result.errorMessage : undefined)) : undefined;

  const copyResult = async (value: string) => {
    try {
      await copyTextToClipboard(value);
      toast.success(liveCopy(() => channelsText.copied));
    } catch {
      toast.error(liveCopy(() => shared.copyFailed));
    }
  };

  return (
    <SettingsPageShell>
      <PageHeader
        title={spec.id}
        crumbs={spec.crumbs}
        secondary={spec.headerAction ? [spec.headerAction] : []}
      />
      <SettingsPageContent>
        <SettingsEntityHeader
          icon={<Wrench />}
          title={spec.title}
          meta={
            <>
              <span className="inline-flex items-center gap-0.5 rounded-chip bg-muted px-1.5 py-0.5 font-mono text-[11px] text-muted-foreground">
                <span>{spec.id}</span>
                <CopyButton value={spec.id} className="size-5" />
              </span>
              {spec.sourceBadge}
              {spec.readOnly ? (
                <Badge tone="outline">{text.readOnly}</Badge>
              ) : (
                <Badge tone="neutral">{text.writable}</Badge>
              )}
              {spec.stream && <Badge tone="outline">{text.streamable}</Badge>}
              {spec.offline && <StatusBadge status="offline" />}
              {spec.extraBadges}
            </>
          }
          description={spec.description || undefined}
        />

        <FormSection
          title={text.debugRun}
          description={text.debugRunHint}
          action={
            argMode === "form" ? (
              <div
                role="group"
                aria-label={text.debugRun}
                className="inline-flex items-center gap-0.5 rounded-card bg-seg-track p-0.5"
              >
                <button
                  type="button"
                  aria-pressed={mode === "form"}
                  onClick={() => switchMode("form")}
                  className={cn(
                    "h-6 rounded-control px-2.5 text-xs whitespace-nowrap transition-colors",
                    mode === "form"
                      ? "bg-background font-medium text-foreground shadow-xs"
                      : "text-muted-foreground hover:text-foreground",
                  )}
                >
                  {text.formTab}
                </button>
                <button
                  type="button"
                  aria-pressed={mode === "json"}
                  onClick={() => switchMode("json")}
                  className={cn(
                    "h-6 rounded-control px-2.5 text-xs whitespace-nowrap transition-colors",
                    mode === "json"
                      ? "bg-background font-medium text-foreground shadow-xs"
                      : "text-muted-foreground hover:text-foreground",
                  )}
                >
                  {text.jsonTab}
                </button>
              </div>
            ) : undefined
          }
        >
          {disabledReason && (
            <div
              role="status"
              className="flex items-start gap-2 rounded-card border border-border-subtle bg-muted/40 px-3.5 py-2.5 text-xs text-muted-foreground"
            >
              <AlertTriangle className="mt-0.5 size-3.5 shrink-0 text-warning" aria-hidden />
              <span>{disabledReason}</span>
            </div>
          )}

          {!spec.readOnly && !disabledReason && (
            <div
              role="status"
              className="flex items-start gap-2 rounded-card border border-warning/30 bg-warning-soft/60 px-3.5 py-2.5 text-xs text-foreground"
            >
              <AlertTriangle className="mt-0.5 size-3.5 shrink-0 text-warning" aria-hidden />
              <span>{text.writableWarning}</span>
            </div>
          )}

          <div className="rounded-card border border-border-subtle bg-card p-4">
            <div className="grid gap-4">
              {spec.rawInput ? (
                <Field label={text.rawInputLabel} hint={text.rawInputHint}>
                  {(p) => (
                    <Textarea
                      {...p}
                      value={params}
                      onChange={(e) => setParams(e.target.value)}
                      className="min-h-32 font-mono text-xs"
                      spellCheck={false}
                    />
                  )}
                </Field>
              ) : effectiveMode === "form" && spec.inputSchema ? (
                <FunctionInput
                  schema={spec.inputSchema}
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
              ) : effectiveMode === "json" ? (
                <div className="grid gap-2">
                  <Textarea
                    aria-label={automationsText.functionInputJsonObject}
                    value={params}
                    onChange={(e) => {
                      setParams(e.target.value);
                      setInvalidFields({});
                    }}
                    className="min-h-40 font-mono text-xs"
                    spellCheck={false}
                  />
                  {Object.entries(validation).map(([path, problem]) => (
                    <p key={path} role="alert" className="text-xs text-destructive">
                      {path ? `${path}: ` : ""}{automationsText[problem]}
                    </p>
                  ))}
                </div>
              ) : (
                <p className="text-sm text-muted-foreground">{channelsText.noParametersRequired}</p>
              )}

              <div className="flex flex-wrap items-center justify-between gap-2 border-t border-border-subtle pt-3">
                <p className="text-xs text-muted-foreground">{text.runRecordedHint}</p>
                <Button
                  type="button"
                  disabled={exec.isPending || runBlocked}
                  onClick={() => exec.mutate()}
                >
                  {exec.isPending ? <Spinner className="size-4" /> : <Play className="size-3.5" aria-hidden />}
                  {spec.streamingOnly ? channelsText.streamingCallsOnly : channelsText.run}
                </Button>
              </div>
            </div>
          </div>
        </FormSection>

        {result && (
          <FormSection
            title={text.runResult}
            description={text.runResultHint}
            action={
              copyableOutput ? (
                <Button
                  type="button"
                  variant="outline"
                  size="sm"
                  onClick={() => void copyResult(copyableOutput)}
                >
                  <Copy className="size-3.5" aria-hidden />
                  {channelsText.copy}
                </Button>
              ) : undefined
            }
          >
            <div data-tool-run-result="" className="grid gap-2.5">
              <div className="flex flex-wrap items-center gap-2 text-xs text-muted-foreground">
                <Badge tone={result.ok ? "success" : "danger"}>
                  {result.ok ? text.runSucceeded : text.runFailed}
                </Badge>
                <span className="tabular">{formatMessage(text.durationMs, { ms: result.durationMs })}</span>
                {result.callID && (
                  <span className="inline-flex items-center gap-1">
                    <span>{channelsText.callId}</span>
                    <span className="inline-flex items-center gap-0.5 rounded-chip bg-muted px-1.5 py-0.5 font-mono text-[11px] text-foreground">
                      <span>{result.callID}</span>
                      <CopyButton value={result.callID} className="size-5" />
                    </span>
                  </span>
                )}
              </div>
              {!result.ok && result.errorMessage && (
                <div role="alert" className="rounded-card border border-destructive/30 bg-destructive/10 px-3.5 py-2.5 text-sm text-destructive">
                  {result.errorMessage}
                </div>
              )}
              {result.output ? (
                <Code>{result.output}</Code>
              ) : result.ok ? (
                <p className="text-sm text-muted-foreground">{text.emptyOutput}</p>
              ) : null}
            </div>
          </FormSection>
        )}

        <FormSection title={text.schemaAndTechInfo} description={text.schemaAndTechInfoHint}>
          <div className="grid gap-3">
            <FormAdvancedSection
              title={text.inputSchema}
              summary={schemaSummaryText(spec.inputSchema, text)}
            >
              <Code>{prettyJSON(spec.inputSchema ?? {})}</Code>
            </FormAdvancedSection>

            {spec.httpConfig && (
              <FormAdvancedSection
                title={text.httpConfig}
                summary={
                  typeof spec.httpConfig.method === "string" && typeof spec.httpConfig.url === "string"
                    ? `${spec.httpConfig.method} ${spec.httpConfig.url}`
                    : text.config
                }
              >
                <Code>{prettyJSON(spec.httpConfig)}</Code>
              </FormAdvancedSection>
            )}

            <FormAdvancedSection title={shared.techInfo} summary={spec.id}>
              <KeyValue
                items={[
                  ...spec.techItems,
                  [text.endpoint, spec.endpointLabel],
                ].map(([k, v]) => [
                  k,
                  <div className="flex min-w-0 items-center gap-1">
                    <span className="min-w-0 truncate font-mono text-xs">{v}</span>
                    <CopyButton value={v} label={shared.copyValue(k)} className="size-6 shrink-0" />
                  </div>,
                ])}
              />
            </FormAdvancedSection>
          </div>
        </FormSection>
      </SettingsPageContent>
    </SettingsPageShell>
  );
}

function ToolNotFoundView({ title }: { title?: string }) {
  const text = useText();
  const navigate = useNavigate();
  return (
    <SettingsPageShell>
      <PageHeader
        title={title || text.notFound}
        crumbs={[{ label: text.title, link: { to: "/ai/tools" } }]}
      />
      <SettingsPageContent>
        <EmptyState
          icon={<Wrench />}
          title={text.notFound}
          description={text.notFoundHint}
          action={
            <Button variant="outline" size="sm" onClick={() => void navigate({ to: "/ai/tools" })}>
              {text.backToTools}
            </Button>
          }
        />
      </SettingsPageContent>
    </SettingsPageShell>
  );
}

export function ChannelToolDetailPage() {
  const text = useText();
  const principal = useCachedPrincipal();
  const { channelID, toolName } = useParams({ strict: false }) as { channelID: string; toolName: string };

  useChannelsLive();

  const channelQuery = useQuery({
    queryKey: channelKeys.detail(channelID),
    enabled: Boolean(channelID),
    queryFn: ({ client: qc }) => readChannel(qc, channelID),
  });
  const toolsQuery = useQuery({
    ...channelToolsQuery(channelID),
    enabled: Boolean(channelID),
  });

  if (channelQuery.isPending || toolsQuery.isPending) {
    return (
      <SettingsPageShell>
        <PageHeader
          title={toolName || text.title}
          crumbs={[{ label: text.title, link: { to: "/ai/tools", search: channelID ? { channel: channelID } : {} } }]}
        />
        <SettingsPageContent>
          <Skeleton className="h-16" />
          <Skeleton className="h-64" />
        </SettingsPageContent>
      </SettingsPageShell>
    );
  }

  if (channelQuery.error || toolsQuery.error) {
    return (
      <SettingsPageShell>
        <PageHeader
          title={toolName || text.title}
          crumbs={[{ label: text.title, link: { to: "/ai/tools", search: channelID ? { channel: channelID } : {} } }]}
        />
        <SettingsPageContent>
          <LoadError
            resource="tools"
            error={channelQuery.error ?? toolsQuery.error}
            onRetry={() => {
              void channelQuery.refetch();
              void toolsQuery.refetch();
            }}
          />
        </SettingsPageContent>
      </SettingsPageShell>
    );
  }

  const channel = channelQuery.data;
  const tool = toolsQuery.data?.items?.find((item) => item.name === toolName);
  if (!tool) {
    return <ToolNotFoundView title={toolName} />;
  }

  const chName = channel ? channelLabel(channel) : channelID;
  const online = Boolean((channel?.online ?? true) && toolsQuery.data?.online !== false);
  const canWrite = principal && typeof principal.kind === "string" ? canWriteChannel(principal, channelID) : true;
  const isStreamingOnly = tool.name === "sync.pull";

  const spec: ToolPlaygroundSpec = {
    title: tool.title || tool.name || toolName,
    id: tool.name || toolName,
    description: tool.description || undefined,
    readOnly: Boolean(tool.readOnly),
    stream: Boolean(tool.stream),
    offline: !online,
    streamingOnly: isStreamingOnly,
    writeBlocked: !tool.readOnly && !canWrite,
    inputSchema: asInputSchema(tool.inputSchema),
    sourceBadge: (
      <Link
        to="/channels/$channelID"
        params={{ channelID }}
        className="inline-flex items-center gap-1 rounded-chip border border-border bg-muted/40 px-2 py-0.5 text-xs text-foreground transition-colors hover:bg-hover"
        data-interface-language-exempt
      >
        <span>{chName}</span>
        <ArrowUpRight className="size-3 text-muted-foreground" aria-hidden />
      </Link>
    ),
    headerAction: {
      label: text.viewChannel,
      icon: ArrowUpRight,
      link: { to: "/channels/$channelID", params: { channelID } },
    },
    crumbs: [
      { label: text.title, link: { to: "/ai/tools", search: { channel: channelID } } },
      { label: chName, link: { to: "/ai/tools", search: { channel: channelID } } },
    ],
    endpointLabel: `POST /api/v1/channels/${channelID}/call`,
    techItems: [
      [text.idLabel, tool.name || toolName],
      [text.channelLabel, channelID],
    ],
    execute: async (argsText, hasSchema) => {
      const parsed = hasSchema ? parseJSONObject(argsText, () => channelsText.arguments) : {};
      return runChannelToolCall(channelID, tool.name!, parsed);
    },
  };

  return <ToolPlaygroundView key={`channel:${channelID}:${toolName}`} spec={spec} />;
}

export function BuiltinToolDetailPage() {
  const text = useText();
  const principal = useCachedPrincipal();
  const isScopedNonAdmin = Boolean(principal && principal.kind === "apikey" && !principal.admin);
  const { toolID } = useParams({ strict: false }) as { toolID: string };
  const listQuery = useQuery(toolsListQuery());

  if (listQuery.isPending) {
    return (
      <SettingsPageShell>
        <PageHeader title={toolID || text.title} crumbs={[{ label: text.title, link: { to: "/ai/tools" } }]} />
        <SettingsPageContent>
          <Skeleton className="h-16" />
          <Skeleton className="h-64" />
        </SettingsPageContent>
      </SettingsPageShell>
    );
  }
  if (listQuery.error) {
    return (
      <SettingsPageShell>
        <PageHeader title={toolID || text.title} crumbs={[{ label: text.title, link: { to: "/ai/tools" } }]} />
        <SettingsPageContent>
          <LoadError resource="tools" error={listQuery.error} onRetry={() => void listQuery.refetch()} />
        </SettingsPageContent>
      </SettingsPageShell>
    );
  }

  const tool = listQuery.data?.find((item) => item.builtin && item.id === toolID);
  if (!tool) return <ToolNotFoundView title={toolID} />;

  const rawInput = tool.kind === "custom";
  const spec: ToolPlaygroundSpec = {
    title: shared.toolTitles[tool.id] ?? tool.name ?? tool.id,
    id: tool.id,
    description: tool.description || undefined,
    readOnly: Boolean(tool.readOnly),
    adminBlocked: isScopedNonAdmin,
    rawInput,
    inputSchema: rawInput ? undefined : asInputSchema(tool.inputSchema),
    sourceBadge: <Badge tone="primary">{text.builtin}</Badge>,
    extraBadges: (
      <>
        {tool.managementOnly && <Badge tone="warning" title={text.managementHint}>{text.managementOnly}</Badge>}
        {!!tool.timeoutSeconds && <Badge tone="outline">{formatMessage(text.timeoutLabel, { seconds: tool.timeoutSeconds })}</Badge>}
      </>
    ),
    crumbs: [{ label: text.title, link: { to: "/ai/tools" } }],
    endpointLabel: "POST /api/v1/call",
    techItems: [[text.idLabel, tool.id]],
    execute: async (argsText, hasSchema) => {
      const args = rawInput
        ? argsText
        : jsonObject(hasSchema ? parseJSONObject(argsText, () => channelsText.arguments) : {});
      return runCatalogToolCall(tool.id, args);
    },
  };

  return <ToolPlaygroundView key={`builtin:${tool.id}`} spec={spec} />;
}

export function CustomToolDetailPage() {
  const text = useText();
  const principal = useCachedPrincipal();
  const isScopedNonAdmin = Boolean(principal && principal.kind === "apikey" && !principal.admin);
  const { toolID } = useParams({ strict: false }) as { toolID: string };
  const listQuery = useQuery(toolsListQuery());

  if (listQuery.isPending) {
    return (
      <SettingsPageShell>
        <PageHeader title={toolID || text.title} crumbs={[{ label: text.title, link: { to: "/ai/tools" } }]} />
        <SettingsPageContent>
          <Skeleton className="h-16" />
          <Skeleton className="h-64" />
        </SettingsPageContent>
      </SettingsPageShell>
    );
  }
  if (listQuery.error) {
    return (
      <SettingsPageShell>
        <PageHeader title={toolID || text.title} crumbs={[{ label: text.title, link: { to: "/ai/tools" } }]} />
        <SettingsPageContent>
          <LoadError resource="tools" error={listQuery.error} onRetry={() => void listQuery.refetch()} />
        </SettingsPageContent>
      </SettingsPageShell>
    );
  }

  const tool = listQuery.data?.find((item) => !item.builtin && item.id === toolID);
  if (!tool) return <ToolNotFoundView title={toolID} />;

  const rawInput = tool.kind === "custom";
  const spec: ToolPlaygroundSpec = {
    title: tool.name || tool.id,
    id: tool.id,
    description: tool.description || undefined,
    readOnly: Boolean(tool.readOnly),
    adminBlocked: isScopedNonAdmin,
    rawInput,
    inputSchema: rawInput ? undefined : asInputSchema(tool.inputSchema),
    sourceBadge: <Badge tone="outline">{text.customHttp}</Badge>,
    extraBadges: tool.timeoutSeconds ? (
      <Badge tone="outline">{formatMessage(text.timeoutLabel, { seconds: tool.timeoutSeconds })}</Badge>
    ) : undefined,
    headerAction: {
      label: text.editConfig,
      icon: Pencil,
      link: { to: "/ai/tools/custom/$toolID/edit", params: { toolID: tool.id } },
    },
    crumbs: [{ label: text.title, link: { to: "/ai/tools" } }],
    endpointLabel: "POST /api/v1/call",
    httpConfig: tool.config,
    techItems: [[text.idLabel, tool.id]],
    execute: async (argsText, hasSchema) => {
      const args = rawInput
        ? argsText
        : jsonObject(hasSchema ? parseJSONObject(argsText, () => channelsText.arguments) : {});
      return runCatalogToolCall(tool.id, args);
    },
  };

  return <ToolPlaygroundView key={`custom:${tool.id}`} spec={spec} />;
}

export function PluginToolDetailPage() {
  const text = useText();
  const principal = useCachedPrincipal();
  const isScopedNonAdmin = Boolean(principal && principal.kind === "apikey" && !principal.admin);
  const { pluginName, toolName } = useParams({ strict: false }) as { pluginName: string; toolName: string };
  const pluginsQuery = useQuery(pluginListQuery(true));

  if (pluginsQuery.isPending) {
    return (
      <SettingsPageShell>
        <PageHeader title={toolName || text.title} crumbs={[{ label: text.title, link: { to: "/ai/tools" } }]} />
        <SettingsPageContent>
          <Skeleton className="h-16" />
          <Skeleton className="h-64" />
        </SettingsPageContent>
      </SettingsPageShell>
    );
  }
  if (pluginsQuery.error) {
    return (
      <SettingsPageShell>
        <PageHeader title={toolName || text.title} crumbs={[{ label: text.title, link: { to: "/ai/tools" } }]} />
        <SettingsPageContent>
          <LoadError resource="tools" error={pluginsQuery.error} onRetry={() => void pluginsQuery.refetch()} />
        </SettingsPageContent>
      </SettingsPageShell>
    );
  }

  const pkg = pluginsQuery.data?.find((item) => item.name === pluginName);
  const fn = pkg?.tools?.find((item) => item.name === toolName);
  if (!pkg || !fn) return <ToolNotFoundView title={toolName} />;

  const callName = pluginToolCallName(pkg.name, fn.name);
  const spec: ToolPlaygroundSpec = {
    title: fn.name,
    id: callName,
    description: fn.description || undefined,
    readOnly: Boolean(fn.readOnly),
    adminBlocked: isScopedNonAdmin,
    inputSchema: asInputSchema(fn.inputSchema),
    sourceBadge: (
      <Link
        to="/settings/plugins/installed/$name"
        params={{ name: pkg.name }}
        search={{ tab: "tools", tool: fn.name }}
        className="inline-flex items-center gap-1 rounded-chip border border-border bg-muted/40 px-2 py-0.5 font-mono text-xs text-foreground transition-colors hover:bg-hover"
        data-interface-language-exempt
      >
        <Puzzle className="size-3 text-muted-foreground" aria-hidden />
        <span>{formatMessage(text.sourcePluginLabel, { origin: pkg.name })}</span>
      </Link>
    ),
    headerAction: {
      label: text.viewPlugin,
      icon: Puzzle,
      link: {
        to: "/settings/plugins/installed/$name",
        params: { name: pkg.name },
        search: { tab: "tools", tool: fn.name },
      },
    },
    crumbs: [{ label: text.title, link: { to: "/ai/tools" } }],
    endpointLabel: "POST /api/v1/call",
    techItems: [
      [text.idLabel, callName],
      [text.pluginLabel, pkg.name],
    ],
    execute: async (argsText, hasSchema) => {
      const parsed = hasSchema ? parseJSONObject(argsText, () => channelsText.arguments) : {};
      return runCatalogToolCall(callName, jsonObject(parsed));
    },
  };

  return <ToolPlaygroundView key={`plugin:${pkg.name}:${fn.name}`} spec={spec} />;
}

export function MCPToolDetailPage() {
  const text = useText();
  const principal = useCachedPrincipal();
  const isScopedNonAdmin = Boolean(principal && principal.kind === "apikey" && !principal.admin);
  const { serverID, toolName } = useParams({ strict: false }) as { serverID: string; toolName: string };
  const detailQuery = useQuery(mcpServerDetailQuery(serverID));

  if (detailQuery.isPending) {
    return (
      <SettingsPageShell>
        <PageHeader title={toolName || text.title} crumbs={[{ label: text.title, link: { to: "/ai/tools" } }]} />
        <SettingsPageContent>
          <Skeleton className="h-16" />
          <Skeleton className="h-64" />
        </SettingsPageContent>
      </SettingsPageShell>
    );
  }
  if (detailQuery.error) {
    return (
      <SettingsPageShell>
        <PageHeader title={toolName || text.title} crumbs={[{ label: text.title, link: { to: "/ai/tools" } }]} />
        <SettingsPageContent>
          <LoadError resource="tools" error={detailQuery.error} onRetry={() => void detailQuery.refetch()} />
        </SettingsPageContent>
      </SettingsPageShell>
    );
  }

  const server = detailQuery.data;
  const tool = server?.tools?.find((item) => item.name === toolName);
  if (!server || !tool) return <ToolNotFoundView title={toolName} />;

  const canonicalName = `mcp.${server.slug}.${tool.name}`;
  const rawOverride = server.toolModes?.[tool.name] ?? tool.overrideMode;
  const overrideMode = isMCPMode(rawOverride) ? rawOverride : undefined;
  const effectiveMode = effectiveMCPToolMode(server.mode, overrideMode);
  const scopeLabel =
    effectiveMode === "enabled"
      ? text.mcpScopeOn
      : effectiveMode === "disabled"
        ? text.mcpScopeOff
        : text.mcpScopeOnDemand;
  const scopeTone =
    effectiveMode === "enabled"
      ? "success"
      : effectiveMode === "disabled"
        ? "outline"
        : "neutral";

  const spec: ToolPlaygroundSpec = {
    title: tool.title || canonicalName,
    id: canonicalName,
    description: tool.description || undefined,
    readOnly: Boolean(tool.readOnlyHint),
    adminBlocked: isScopedNonAdmin,
    inputSchema: asInputSchema(tool.inputSchema),
    sourceBadge: (
      <Link
        to="/ai/mcp/$serverID"
        params={{ serverID: server.id }}
        className="inline-flex items-center gap-1 rounded-chip border border-border bg-muted/40 px-2 py-0.5 text-xs text-foreground transition-colors hover:bg-hover"
        data-interface-language-exempt
      >
        <Server className="size-3 text-muted-foreground" aria-hidden />
        <span>{formatMessage(text.sourceMcpLabel, { origin: server.name })}</span>
      </Link>
    ),
    extraBadges: (
      <>
        <Badge tone={scopeTone}>{scopeLabel}</Badge>
        {overrideMode !== undefined && <Badge tone="outline">{text.mcpScopeOverride}</Badge>}
      </>
    ),
    headerAction: {
      label: text.manageServer,
      icon: Server,
      link: { to: "/ai/mcp/$serverID", params: { serverID: server.id } },
    },
    crumbs: [{ label: text.title, link: { to: "/ai/tools" } }],
    endpointLabel: "POST /api/v1/call",
    techItems: [
      [text.idLabel, canonicalName],
      [text.mcp, server.name],
    ],
    execute: async (argsText, hasSchema) => {
      const parsed = hasSchema ? parseJSONObject(argsText, () => channelsText.arguments) : {};
      return runCatalogToolCall(canonicalName, jsonObject(parsed));
    },
  };

  return <ToolPlaygroundView key={`mcp:${server.id}:${tool.name}`} spec={spec} />;
}
