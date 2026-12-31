import { useQuery } from "@tanstack/react-query";
import { Code2, Loader2, Lock, Play } from "lucide-react";
import { useEffect, useMemo, useState } from "react";
import { fieldKind, type InputSchema } from "@/components/function-input";
import { SegmentedControl } from "@/components/plugins/plugin-ui-meta";
import { Button } from "@/components/ui/button";
import { Badge } from "@/components/ui/display";
import { Input, Switch, Textarea } from "@/components/ui/form";
import { client, errorMessage, unwrap, type Schemas } from "@/lib/api";
import { tokenizeJson, type PluginDetail } from "@/lib/plugin-helpers";
import { pluginFilesQuery } from "@/lib/plugins";
import { cn } from "@/lib/utils";
import { formatMessage } from "@/locales/format-message";
import { pt } from "@/locales/plugins";

type ToolRunRecord = {
  id: number;
  toolName: string;
  args: Record<string, unknown>;
  ms: number;
  at: string;
  ok: boolean;
  output?: unknown;
  rawOutput?: string;
  error?: string;
};

type ManifestToolMeta = {
  script?: string;
  redactInput?: boolean;
};

function parseManifestTools(content: string | undefined): Record<string, ManifestToolMeta> {
  if (!content) return {};
  try {
    const parsed = JSON.parse(content) as { tools?: Record<string, ManifestToolMeta> };
    return parsed?.tools && typeof parsed.tools === "object" ? parsed.tools : {};
  } catch {
    return {};
  }
}

function nowTimeString(): string {
  const d = new Date();
  const z = (n: number) => String(n).padStart(2, "0");
  return `${z(d.getHours())}:${z(d.getMinutes())}:${z(d.getSeconds())}`;
}

const REDACTED_PLACEHOLDER = "••••••••";

function toolShortName(packageName: string, toolName: string): string {
  const prefix = `${packageName}.`;
  return toolName.startsWith(prefix) ? toolName.slice(prefix.length) : toolName;
}

function toolCallName(packageName: string, toolName: string): string {
  const prefix = `${packageName}.`;
  return toolName.startsWith(prefix) ? toolName : `${prefix}${toolName}`;
}

function redactArgsObject(
  args: Record<string, unknown>,
  schema: InputSchema,
  redactAll: boolean,
): Record<string, unknown> {
  const out: Record<string, unknown> = {};
  for (const [key, val] of Object.entries(args)) {
    const prop = schema.properties?.[key];
    const shouldMask = redactAll || Boolean(prop?.writeOnly);
    out[key] = shouldMask && val !== undefined && val !== null && val !== "" ? REDACTED_PLACEHOLDER : val;
  }
  return out;
}

function mergeRedactedJsonArgs(
  parsed: Record<string, unknown>,
  prev: Record<string, unknown>,
  schema: InputSchema,
  redactAll: boolean,
): Record<string, unknown> {
  const merged: Record<string, unknown> = { ...parsed };
  for (const [key, val] of Object.entries(parsed)) {
    const prop = schema.properties?.[key];
    const isSensitive = redactAll || Boolean(prop?.writeOnly);
    if (isSensitive && val === REDACTED_PLACEHOLDER && key in prev) {
      merged[key] = prev[key];
    }
  }
  return merged;
}

type ToolArgError = { kind: "invalid_json" } | { kind: "missing"; fields: string[] };

export function DetailToolsTab({
  detail,
  initialTool,
  onOpenSource,
  onViewLogs,
}: {
  detail: PluginDetail;
  initialTool?: string;
  onOpenSource: (file: string) => void;
  onViewLogs: () => void;
}) {
  const versionKey = `${detail.digest ?? ""}:${detail.epoch ?? ""}`;
  const resolveInitialTool = (wanted?: string): string => {
    if (!wanted) return detail.tools[0]?.name ?? "";
    const exact = detail.tools.find(
      (t) => t.name === wanted || toolShortName(detail.name, t.name) === wanted || toolCallName(detail.name, t.name) === wanted,
    );
    return exact?.name ?? detail.tools[0]?.name ?? "";
  };

  const [search, setSearch] = useState("");
  const [selectedName, setSelectedName] = useState(() => resolveInitialTool(initialTool));
  const [argModeByTool, setArgModeByTool] = useState<Record<string, "form" | "json">>({});
  const [argsByTool, setArgsByTool] = useState<Record<string, Record<string, unknown>>>({});
  const [jsonTextByTool, setJsonTextByTool] = useState<Record<string, string>>({});
  const [argErrByTool, setArgErrByTool] = useState<Record<string, ToolArgError | null>>({});
  const [runningTool, setRunningTool] = useState<string | null>(null);
  const [runs, setRuns] = useState<ToolRunRecord[]>([]);
  const [pickedRunID, setPickedRunID] = useState<number>(0);

  useEffect(() => {
    if (!initialTool) return;
    const matched = detail.tools.find(
      (t) => t.name === initialTool || toolShortName(detail.name, t.name) === initialTool || toolCallName(detail.name, t.name) === initialTool,
    );
    if (matched) {
      setSelectedName(matched.name);
      setPickedRunID(0);
    }
  }, [initialTool, detail.name, detail.tools]);

  const needsManifestFallback = detail.tools.some(
    (t) => !t.script || typeof t.redactInput !== "boolean",
  );
  const manifestFileQuery = useQuery({
    ...pluginFilesQuery(detail.name, "plugin.json", versionKey),
    enabled: needsManifestFallback,
  });

  const manifestTools = useMemo(
    () => parseManifestTools(manifestFileQuery.data?.content),
    [manifestFileQuery.data?.content],
  );

  const activeTool = detail.tools.find((t) => t.name === selectedName) ?? detail.tools[0];
  const toolRuns = useMemo(
    () => (activeTool ? runs.filter((r) => r.toolName === activeTool.name) : []),
    [runs, activeTool],
  );
  const activeRun = toolRuns.find((r) => r.id === pickedRunID) ?? toolRuns[0] ?? null;
  const outputTokens = useMemo(
    () => (activeRun?.ok && activeRun.output !== undefined ? tokenizeJson(activeRun.output) : []),
    [activeRun],
  );

  if (!activeTool) {
    return (
      <div className="rounded-card border border-border bg-card px-4 py-3 text-sm text-muted-foreground">
        {pt("ToolsEmpty")}
      </div>
    );
  }

  const filteredTools = detail.tools.filter((t) =>
    !search.trim() || t.name.toLowerCase().includes(search.trim().toLowerCase()),
  );
  const activeShortName = toolShortName(detail.name, activeTool.name);
  const meta = manifestTools[activeShortName] ?? manifestTools[activeTool.name];
  const scriptFile = activeTool.script || meta?.script || `tools/${activeShortName}.ts`;
  const redactInput: boolean =
    typeof activeTool.redactInput === "boolean"
      ? activeTool.redactInput
      : meta
        ? Boolean(meta.redactInput)
        : true;

  const schema = (activeTool.inputSchema && typeof activeTool.inputSchema === "object"
    ? activeTool.inputSchema
    : {}) as InputSchema;
  const propsEntries = Object.entries(schema.properties ?? {});
  const requiredSet = new Set(schema.required ?? []);
  const hasFields = propsEntries.length > 0;
  const isFreeform = !hasFields && schema.additionalProperties !== false && Object.keys(schema).length > 0;
  const takesInput = hasFields || isFreeform;

  const mode: "form" | "json" = isFreeform ? "json" : (argModeByTool[activeTool.name] ?? "form");
  const currentArgs = argsByTool[activeTool.name] ?? {};
  const redactedCurrentArgs = redactArgsObject(currentArgs, schema, redactInput);
  const currentJson = jsonTextByTool[activeTool.name] ?? JSON.stringify(redactedCurrentArgs, null, 2);
  const currentArgErr = argErrByTool[activeTool.name] ?? null;
  const currentErrText = currentArgErr
    ? currentArgErr.kind === "invalid_json"
      ? pt("ConfigInvalidJson")
      : formatMessage(pt("ToolsRequiredMissing"), { fields: currentArgErr.fields.join("、") })
    : "";
  const isBusy = runningTool === activeTool.name;

  const updateArg = (key: string, value: unknown) => {
    setArgsByTool((prev) => ({
      ...prev,
      [activeTool.name]: { ...(prev[activeTool.name] ?? {}), [key]: value },
    }));
    setArgErrByTool((prev) => ({ ...prev, [activeTool.name]: null }));
  };

  const handleJsonChange = (text: string) => {
    setJsonTextByTool((prev) => ({ ...prev, [activeTool.name]: text }));
    try {
      const parsed = JSON.parse(text || "{}") as unknown;
      if (!parsed || typeof parsed !== "object" || Array.isArray(parsed)) {
        setArgErrByTool((prev) => ({ ...prev, [activeTool.name]: { kind: "invalid_json" } }));
        return;
      }
      setArgsByTool((prev) => ({
        ...prev,
        [activeTool.name]: mergeRedactedJsonArgs(
          parsed as Record<string, unknown>,
          prev[activeTool.name] ?? {},
          schema,
          redactInput,
        ),
      }));
      setArgErrByTool((prev) => ({ ...prev, [activeTool.name]: null }));
    } catch {
      setArgErrByTool((prev) => ({ ...prev, [activeTool.name]: { kind: "invalid_json" } }));
    }
  };

  const handleRun = async () => {
    if (isBusy || currentArgErr) return;
    const missing = propsEntries
      .filter(([key, prop]) => {
        if (!requiredSet.has(key)) return false;
        const kind = fieldKind(prop);
        const val = currentArgs[key];
        if (kind === "boolean") return val === undefined;
        return val === undefined || val === null || val === "";
      })
      .map(([key]) => key);
    if (missing.length > 0) {
      setArgErrByTool((prev) => ({
        ...prev,
        [activeTool.name]: { kind: "missing", fields: missing },
      }));
      return;
    }

    const payloadArgs: Record<string, unknown> = {};
    for (const [key, val] of Object.entries(currentArgs)) {
      if (val === "" && !requiredSet.has(key)) continue;
      const prop = schema.properties?.[key];
      const kind = prop ? fieldKind(prop) : "";
      if ((kind === "number" || kind === "integer") && typeof val === "string" && val.trim() !== "") {
        const num = Number(val);
        payloadArgs[key] = Number.isFinite(num) ? num : val;
      } else {
        payloadArgs[key] = val;
      }
    }

    const maskedDisplayArgs = redactArgsObject(payloadArgs, schema, redactInput);

    setRunningTool(activeTool.name);
    setPickedRunID(0);
    const start = performance.now();
    try {
      const res = await unwrap<Schemas["http.CallFunctionResp"]>(
        client.POST("/api/v1/call", {
          body: { name: toolCallName(detail.name, activeTool.name), args: payloadArgs },
        }),
      );
      const ms = Math.max(1, Math.round(performance.now() - start));
      let parsedOutput: unknown = res.output;
      if (typeof res.output === "string") {
        try {
          parsedOutput = JSON.parse(res.output);
        } catch {
          parsedOutput = res.output;
        }
      }
      setRuns((prev) => [
        {
          id: Date.now(),
          toolName: activeTool.name,
          args: maskedDisplayArgs,
          ms,
          at: nowTimeString(),
          ok: true,
          output: parsedOutput,
          rawOutput: res.output,
        },
        ...prev,
      ]);
    } catch (err) {
      const ms = Math.max(1, Math.round(performance.now() - start));
      setRuns((prev) => [
        {
          id: Date.now(),
          toolName: activeTool.name,
          args: maskedDisplayArgs,
          ms,
          at: nowTimeString(),
          ok: false,
          error: errorMessage(err),
        },
        ...prev,
      ]);
    } finally {
      setRunningTool(null);
    }
  };

  return (
    <div className="flex flex-wrap items-stretch overflow-hidden rounded-card border border-border bg-card">
      <div
        aria-label={pt("TabTools")}
        className="grid w-full min-w-0 flex-[1_1_248px] content-start gap-0.5 p-2 sm:max-w-[280px]"
      >
        {detail.tools.length > 6 && (
          <Input
            type="search"
            aria-label={pt("ToolsSearchPlaceholder")}
            placeholder={pt("ToolsSearchPlaceholder")}
            value={search}
            onChange={(e) => setSearch(e.target.value)}
            autoCapitalize="none"
            autoCorrect="off"
            spellCheck={false}
            autoComplete="off"
            className="mb-1 h-7 text-xs"
          />
        )}
        {filteredTools.map((tool) => {
          const shortName = toolShortName(detail.name, tool.name);
          const toolMeta = manifestTools[shortName] ?? manifestTools[tool.name];
          const toolRedacted = typeof tool.redactInput === "boolean" ? tool.redactInput : Boolean(toolMeta?.redactInput);
          const last = runs.find((r) => r.toolName === tool.name);
          const selected = tool.name === activeTool.name;
          return (
            <button
              key={tool.name}
              type="button"
              aria-pressed={selected}
              onClick={() => {
                setSelectedName(tool.name);
                setPickedRunID(0);
              }}
              className={cn(
                "flex w-full items-center gap-1.5 rounded-control px-2.5 py-2 text-left text-sm transition-colors outline-none focus-visible:ring-2 focus-visible:ring-ring",
                selected ? "bg-primary-soft font-medium text-foreground" : "text-foreground hover:bg-hover",
              )}
            >
              <span className="min-w-0 flex-1 truncate font-mono text-xs">{tool.name}</span>
              {tool.agentVisible === false && (
                <Badge tone="neutral" className="h-[18px] rounded-[4px] border-0 px-1.5 text-[11px] font-normal">
                  {pt("ToolsBackgroundChip")}
                </Badge>
              )}
              {toolRedacted && (
                <span title={pt("ToolsRedactChip")} className="text-muted-foreground">
                  <Lock className="size-3" aria-hidden />
                </span>
              )}
              {last && (
                <span
                  className={cn("size-1.5 shrink-0 rounded-full", last.ok ? "bg-success" : "bg-destructive")}
                  title={last.ok ? pt("ToolsSuccess") : pt("ToolsFailed")}
                />
              )}
            </button>
          );
        })}
      </div>

      <div className="grid min-w-0 flex-[999_1_460px] content-start gap-5 border-t border-border-subtle px-5 py-5 sm:border-t-0 sm:border-l">
        <div className="grid gap-1.5">
          <div className="flex flex-wrap items-center gap-x-3 gap-y-1.5">
            <h2 className="min-w-0 flex-1 font-mono text-[17px] font-semibold text-foreground wrap-anywhere">
              {activeTool.name}
            </h2>
            <button
              type="button"
              title={pt("ViewSource")}
              onClick={() => onOpenSource(scriptFile)}
              className="inline-flex max-w-full items-center gap-1.5 rounded-[5px] bg-muted px-2 py-0.5 font-mono text-xs text-foreground transition-colors hover:bg-active"
            >
              <Code2 className="size-3 shrink-0 text-faint" aria-hidden />
              <span className="truncate">{scriptFile}</span>
            </button>
          </div>
          <p className="text-sm text-muted-foreground">{activeTool.description}</p>
          <div className="flex flex-wrap gap-1.5">
            <Badge
              tone={activeTool.readOnly ? "neutral" : "warning"}
              className="rounded-[4px] border-0 px-1.5 py-0 text-xs font-normal"
            >
              {activeTool.readOnly ? pt("ToolsReadOnlyChip") : pt("ToolsWritableChip")}
            </Badge>
            {activeTool.agentVisible === false && (
              <Badge tone="neutral" className="rounded-[4px] border-0 px-1.5 py-0 text-xs font-normal">
                {pt("ToolsBackgroundChip")}
              </Badge>
            )}
            {redactInput && (
              <Badge tone="neutral" className="rounded-[4px] border-0 px-1.5 py-0 text-xs font-normal">
                {pt("ToolsRedactChip")}
              </Badge>
            )}
          </div>
        </div>

        <div className="grid gap-3">
          {takesInput && (
            <div className="flex items-center gap-2">
              <h3 className="flex-1 text-sm font-semibold text-foreground">{pt("ToolsInputTitle")}</h3>
              {hasFields && (
                <SegmentedControl<"form" | "json">
                  ariaLabel={pt("ToolsInputTitle")}
                  value={mode}
                  onChange={(next) => {
                    if (next === "json") {
                      setJsonTextByTool((prev) => ({
                        ...prev,
                        [activeTool.name]: JSON.stringify(
                          redactArgsObject(currentArgs, schema, redactInput),
                          null,
                          2,
                        ),
                      }));
                    }
                    setArgModeByTool((prev) => ({ ...prev, [activeTool.name]: next }));
                  }}
                  options={[
                    { value: "form", label: pt("ConfigModeForm") },
                    { value: "json", label: pt("ConfigModeJson") },
                  ]}
                />
              )}
            </div>
          )}

          {hasFields && mode === "form" && (
            <div className="grid gap-2.5">
              {propsEntries.map(([key, prop]) => {
                const kind = fieldKind(prop);
                const required = requiredSet.has(key);
                const val = currentArgs[key];
                const isSecretField = Boolean(prop.writeOnly || redactInput);
                return (
                  <div
                    key={key}
                    className="grid min-h-8 grid-cols-1 items-center gap-1.5 sm:grid-cols-[128px_minmax(0,1fr)] sm:gap-3"
                  >
                    <label className="truncate font-mono text-xs text-foreground" title={prop.description || key}>
                      {key}
                      {required && <span className="text-destructive"> *</span>}
                    </label>
                    {kind === "enum" && prop.enum ? (
                      <SegmentedControl<string>
                        ariaLabel={key}
                        value={String(val ?? "")}
                        onChange={(next) => updateArg(key, next)}
                        className="justify-self-start"
                        options={prop.enum.map((o) => ({ value: String(o), label: String(o) }))}
                      />
                    ) : kind === "boolean" ? (
                      <Switch
                        checked={Boolean(val)}
                        aria-label={key}
                        onCheckedChange={(checked) => updateArg(key, checked)}
                      />
                    ) : (
                      <Input
                        type={isSecretField ? "password" : kind === "number" || kind === "integer" ? "number" : "text"}
                        autoComplete="off"
                        aria-label={key}
                        placeholder={prop.description || ""}
                        value={val === undefined || val === null ? "" : String(val)}
                        onChange={(e) => updateArg(key, e.target.value)}
                        className="font-mono text-xs"
                      />
                    )}
                  </div>
                );
              })}
            </div>
          )}

          {takesInput && mode === "json" && (
            <Textarea
              rows={5}
              spellCheck={false}
              aria-label={`${pt("ToolsInputTitle")} JSON`}
              value={currentJson}
              onChange={(e) => handleJsonChange(e.target.value)}
              className="font-mono text-xs"
            />
          )}

          {currentErrText && (
            <p role="alert" className="text-xs text-destructive">{currentErrText}</p>
          )}

          <div>
            <Button disabled={isBusy} onClick={() => void handleRun()}>
              {isBusy ? <Loader2 className="size-3.5 animate-spin" /> : <Play className="size-3.5" />}
              {isBusy ? pt("ToolsRunning") : pt("ToolsRun")}
            </Button>
          </div>
        </div>

        {activeRun && !isBusy && (
          <div className="grid gap-3 border-t border-border-subtle pt-5">
            <div className="flex flex-wrap items-center gap-2.5">
              <h3 className="text-sm font-semibold text-foreground">{pt("ToolsResultTitle")}</h3>
              <Badge
                tone={activeRun.ok ? "success" : "danger"}
                className="rounded-[4px] border-0 px-1.5 py-0 text-xs font-normal"
              >
                {activeRun.ok ? pt("ToolsSuccess") : pt("ToolsFailed")}
              </Badge>
              <span className="text-xs tabular text-muted-foreground">{activeRun.ms} ms</span>
              <span className="text-xs tabular text-muted-foreground">{activeRun.at}</span>
              <span className="flex-1" />
              <button
                type="button"
                onClick={onViewLogs}
                className="text-xs text-foreground underline decoration-input underline-offset-3 hover:decoration-current"
              >
                {pt("ViewLogs")}
              </button>
            </div>

            {activeRun.error && (
              <p role="alert" className="rounded-card bg-destructive-soft px-3.5 py-2.5 text-sm text-destructive wrap-anywhere">
                {activeRun.error}
              </p>
            )}

            {activeRun.ok && (
              <pre
                aria-label={pt("ToolsResultTitle")}
                className="max-h-[280px] overflow-auto rounded-card bg-muted p-3.5 font-mono text-xs leading-relaxed whitespace-pre-wrap wrap-anywhere"
              >
                {outputTokens.map((tok, i) => (
                  <span
                    key={i}
                    className={
                      tok.kind === "string"
                        ? "text-[var(--document-code-string)]"
                        : tok.kind === "literal"
                          ? "text-[var(--document-code-type)]"
                          : "text-foreground"
                    }
                  >
                    {tok.text}
                  </span>
                ))}
              </pre>
            )}

            <details className="text-xs">
              <summary className="cursor-pointer text-muted-foreground">{pt("ToolsDetailsSummary")}</summary>
              <pre className="mt-2 overflow-auto rounded-card bg-muted p-3 font-mono text-xs text-foreground whitespace-pre-wrap wrap-anywhere">
                {`${pt("ToolsInputTitle")} ${JSON.stringify(redactArgsObject(activeRun.args, schema, redactInput))}`}
              </pre>
            </details>

            {toolRuns.length > 1 && (
              <div className="flex flex-wrap items-center gap-1.5">
                <span className="text-xs text-muted-foreground">{pt("ToolsHistoryLabel")}</span>
                {toolRuns
                  .filter((r) => r.id !== activeRun.id)
                  .slice(0, 5)
                  .map((r) => (
                    <button
                      key={r.id}
                      type="button"
                      onClick={() => setPickedRunID(r.id)}
                      className="inline-flex h-5 items-center gap-1.5 rounded-[4px] bg-muted px-1.5 text-xs tabular text-muted-foreground hover:text-foreground"
                    >
                      <span className={cn("size-1.5 rounded-full", r.ok ? "bg-success" : "bg-destructive")} />
                      {r.at}
                    </button>
                  ))}
              </div>
            )}
          </div>
        )}
      </div>
    </div>
  );
}
