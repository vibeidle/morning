import { AlertTriangle, CheckCircle2, Plug, XCircle } from "lucide-react";
import { useEffect, useRef, useState } from "react";
import { Button } from "@/components/ui/button";
import { Badge, Spinner } from "@/components/ui/display";
import {
  client,
  errorMessage,
  unwrap,
  type ProbeMCPServerReq,
  type ProbeMCPServerResp,
} from "@/lib/api";
import { formatMessage } from "@/locales/format-message";
import { mcpText } from "@/locales/mcp";
import { useLocale } from "@/locales/runtime";

const PROBE_TIMEOUT_MS = 20_000;

type ProbeState =
  | { status: "idle" }
  | { status: "running" }
  | { status: "done"; key: string; result: ProbeMCPServerResp }
  | { status: "error"; key: string; error: unknown };

export interface MCPProbePanelProps {
  serverID?: string;
  buildRequest: () => ProbeMCPServerReq;
  canProbe: boolean;
  blockedReason?: string;
  connectionKey: string;
}

/**
 * MCPProbePanel performs stateless connection testing against POST /api/v1/mcp-servers/probe
 * with a 20-second AbortController timeout and staleness detection when connection inputs change.
 */
export function MCPProbePanel({
  serverID,
  buildRequest,
  canProbe,
  blockedReason,
  connectionKey,
}: MCPProbePanelProps) {
  useLocale();
  const [state, setState] = useState<ProbeState>({ status: "idle" });
  const abortRef = useRef<AbortController | null>(null);
  const timerRef = useRef<ReturnType<typeof setTimeout> | null>(null);

  const cleanup = () => {
    if (timerRef.current) {
      clearTimeout(timerRef.current);
      timerRef.current = null;
    }
    if (abortRef.current) {
      abortRef.current.abort();
      abortRef.current = null;
    }
  };

  useEffect(() => cleanup, []);

  const runProbe = async () => {
    if (!canProbe) return;
    cleanup();
    const controller = new AbortController();
    abortRef.current = controller;
    const keySnapshot = connectionKey;
    const body = buildRequest();
    if (serverID && !body.id) {
      body.id = serverID;
    }

    setState({ status: "running" });
    timerRef.current = setTimeout(() => {
      controller.abort();
    }, PROBE_TIMEOUT_MS);

    try {
      const result = await unwrap<ProbeMCPServerResp>(
        client.POST("/api/v1/mcp-servers/probe", {
          body,
          signal: controller.signal,
        }),
      );
      if (abortRef.current !== controller) return;
      if (timerRef.current) {
        clearTimeout(timerRef.current);
        timerRef.current = null;
      }
      abortRef.current = null;
      setState({ status: "done", key: keySnapshot, result });
    } catch (err) {
      if (timerRef.current) {
        clearTimeout(timerRef.current);
        timerRef.current = null;
      }
      const wasCurrent = abortRef.current === controller;
      if (!wasCurrent) return;
      abortRef.current = null;
      if (controller.signal.aborted) {
        setState({ status: "idle" });
        return;
      }
      setState({ status: "error", key: keySnapshot, error: err });
    }
  };

  const cancelProbe = () => {
    cleanup();
    setState({ status: "idle" });
  };

  const isStale =
    (state.status === "done" || state.status === "error") && state.key !== connectionKey;

  return (
    <div className="grid min-w-0 gap-3 rounded-card border bg-card p-3.5 text-xs">
      <p className="leading-relaxed text-muted-foreground">{mcpText.probeIdleHint}</p>

      <div className="flex flex-wrap items-center gap-2">
        {state.status === "running" ? (
          <Button type="button" size="sm" variant="outline" onClick={cancelProbe}>
            {mcpText.probeCancelButton}
          </Button>
        ) : (
          <Button
            type="button"
            size="sm"
            variant="outline"
            disabled={!canProbe}
            onClick={() => void runProbe()}
          >
            <Plug className="size-3.5" aria-hidden />
            {mcpText.probeButton}
          </Button>
        )}
      </div>

      {blockedReason && !canProbe && (
        <p className="text-[11px] leading-relaxed text-warning">{blockedReason}</p>
      )}

      {state.status === "running" && (
        <div className="flex items-center gap-2 rounded-control border border-border-subtle bg-muted/30 px-2.5 py-2 text-muted-foreground">
          <Spinner className="size-3.5" />
          <span>{mcpText.probeTesting}</span>
        </div>
      )}

      {isStale && (
        <div
          role="status"
          className="flex items-start gap-2 rounded-control border border-warning/30 bg-warning-soft px-2.5 py-2 text-warning"
        >
          <AlertTriangle className="mt-0.5 size-3.5 shrink-0" aria-hidden />
          <span>{mcpText.probeStaleNotice}</span>
        </div>
      )}

      {state.status === "error" && (
        <div
          role="alert"
          className="grid gap-1 rounded-control border border-destructive/30 bg-destructive-soft p-2.5 text-destructive"
        >
          <div className="flex items-center gap-1.5 font-medium">
            <XCircle className="size-3.5 shrink-0" aria-hidden />
            <span>{mcpText.probeFailedTitle}</span>
          </div>
          <p className="wrap-anywhere">{errorMessage(state.error)}</p>
        </div>
      )}

      {state.status === "done" && !state.result.ok && (
        <div
          role="alert"
          className="grid gap-1 rounded-control border border-destructive/30 bg-destructive-soft p-2.5 text-destructive"
        >
          <div className="flex items-center gap-1.5 font-medium">
            <XCircle className="size-3.5 shrink-0" aria-hidden />
            <span>{mcpText.probeFailedTitle}</span>
          </div>
          {state.result.error && <p className="wrap-anywhere">{state.result.error}</p>}
        </div>
      )}

      {state.status === "done" && state.result.ok && (
        <div className="grid min-w-0 gap-2.5">
          <div className="grid gap-1 rounded-control border border-success/30 bg-success-soft p-2.5 text-success">
            <div className="flex items-center gap-1.5 font-medium">
              <CheckCircle2 className="size-3.5 shrink-0" aria-hidden />
              <span>{mcpText.probeSuccessTitle}</span>
            </div>
            <p className="tabular text-[11px]">
              {formatMessage(mcpText.probeSuccessSummary, {
                tools: state.result.tools.length,
                resources: state.result.resources.length,
                templates: state.result.resourceTemplates.length,
                ms: state.result.latencyMs,
              })}
            </p>
            {(state.result.protocolVersion || state.result.serverName) && (
              <div className="flex flex-wrap gap-1 pt-0.5">
                {state.result.protocolVersion && (
                  <Badge tone="outline">{state.result.protocolVersion}</Badge>
                )}
                {state.result.serverName && (
                  <Badge tone="outline">
                    {state.result.serverVersion
                      ? `${state.result.serverName} ${state.result.serverVersion}`
                      : state.result.serverName}
                  </Badge>
                )}
              </div>
            )}
          </div>

          {state.result.tools.length === 0 && (
            <p className="rounded-control border border-border-subtle bg-muted/30 px-2.5 py-2 text-muted-foreground">
              {mcpText.probeNoToolsNotice}
            </p>
          )}

          {state.result.warnings && state.result.warnings.length > 0 && (
            <div className="grid gap-1 rounded-control border border-warning/30 bg-warning-soft p-2.5 text-warning">
              <span className="font-medium">{mcpText.detailWarningsTitle}</span>
              <ul className="grid list-disc gap-0.5 pl-4">
                {state.result.warnings.map((w, idx) => (
                  <li key={idx} className="wrap-anywhere">{w}</li>
                ))}
              </ul>
            </div>
          )}

          {state.result.tools.length > 0 && (
            <details open className="rounded-control border border-border-subtle bg-muted/20 p-2">
              <summary className="cursor-pointer font-medium text-foreground">
                {mcpText.toolsSectionTitle} ({state.result.tools.length})
              </summary>
              <ul className="mt-2 grid max-h-48 gap-1 overflow-y-auto">
                {state.result.tools.map((tool) => (
                  <li key={tool.name} className="grid gap-0.5 border-b border-border-subtle pb-1 last:border-b-0 last:pb-0">
                    <span className="truncate font-mono text-[11px] font-medium text-foreground" title={tool.name}>
                      {tool.name}
                    </span>
                    {tool.description && (
                      <span className="line-clamp-2 text-[11px] text-muted-foreground">
                        {tool.description}
                      </span>
                    )}
                  </li>
                ))}
              </ul>
            </details>
          )}

          {state.result.resources.length > 0 && (
            <details className="rounded-control border border-border-subtle bg-muted/20 p-2">
              <summary className="cursor-pointer font-medium text-foreground">
                {mcpText.resourcesStaticHeading} ({state.result.resources.length})
              </summary>
              <ul className="mt-2 grid max-h-40 gap-1 overflow-y-auto">
                {state.result.resources.map((res) => (
                  <li key={res.uri} className="grid gap-0.5 border-b border-border-subtle pb-1 last:border-b-0 last:pb-0">
                    <span className="truncate font-medium text-foreground">{res.title || res.name}</span>
                    <span className="truncate font-mono text-[11px] text-muted-foreground" title={res.uri}>
                      {res.uri}
                    </span>
                  </li>
                ))}
              </ul>
            </details>
          )}

          {state.result.resourceTemplates.length > 0 && (
            <details className="rounded-control border border-border-subtle bg-muted/20 p-2">
              <summary className="cursor-pointer font-medium text-foreground">
                {mcpText.resourcesTemplatesHeading} ({state.result.resourceTemplates.length})
              </summary>
              <ul className="mt-2 grid max-h-40 gap-1 overflow-y-auto">
                {state.result.resourceTemplates.map((tpl) => (
                  <li key={tpl.uriTemplate} className="grid gap-0.5 border-b border-border-subtle pb-1 last:border-b-0 last:pb-0">
                    <span className="truncate font-medium text-foreground">{tpl.title || tpl.name}</span>
                    <span className="truncate font-mono text-[11px] text-muted-foreground" title={tpl.uriTemplate}>
                      {tpl.uriTemplate}
                    </span>
                  </li>
                ))}
              </ul>
            </details>
          )}
        </div>
      )}
    </div>
  );
}
