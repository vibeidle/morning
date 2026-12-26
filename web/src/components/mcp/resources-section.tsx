import { AlertTriangle, ChevronDown, ChevronRight, FileText, Layers } from "lucide-react";
import { useEffect, useMemo, useRef, useState } from "react";
import { CopyButton, Section } from "@/components/common";
import { MCPResourcePreview, type ResourcePreviewState } from "@/components/mcp/resource-preview";
import { Button } from "@/components/ui/button";
import { Badge } from "@/components/ui/display";
import { Field, Input } from "@/components/ui/form";
import {
  ApiError,
  client,
  unwrap,
  type MCPResource,
  type MCPResourceTemplate,
  type MCPServerDetail,
  type ReadMCPResourceResp,
} from "@/lib/api";
import {
  expandMCPURITemplate,
  isDisallowedResourceURI,
  parseMCPURITemplate,
} from "@/lib/mcp";
import { cn } from "@/lib/utils";
import { formatMessage } from "@/locales/format-message";
import { mcpText } from "@/locales/mcp";
import { useLocale } from "@/locales/runtime";

type TemplateSegment =
  | { kind: "literal"; text: string }
  | { kind: "param"; name: string; reserved: boolean; rawExpr: string };

function tokenizeURITemplate(template: string): TemplateSegment[] {
  const out: TemplateSegment[] = [];
  let cursor = 0;
  for (let i = 0; i < template.length; i += 1) {
    if (template[i] !== "{") continue;
    const close = template.indexOf("}", i + 1);
    if (close < 0) break;
    if (i > cursor) {
      out.push({ kind: "literal", text: template.slice(cursor, i) });
    }
    const rawExpr = template.slice(i, close + 1);
    const expr = template.slice(i + 1, close);
    const reserved = expr.startsWith("+");
    const name = reserved ? expr.slice(1) : expr;
    out.push({ kind: "param", name, reserved, rawExpr });
    i = close;
    cursor = close + 1;
  }
  if (cursor < template.length) {
    out.push({ kind: "literal", text: template.slice(cursor) });
  }
  return out;
}

function StaticResourceRow({
  serverID,
  serverDisabled,
  resource,
}: {
  serverID: string;
  serverDisabled: boolean;
  resource: MCPResource;
}) {
  useLocale();
  const [open, setOpen] = useState(false);
  const [preview, setPreview] = useState<ResourcePreviewState | null>(null);
  const abortRef = useRef<AbortController | null>(null);
  const requestSeqRef = useRef(0);

  useEffect(() => {
    return () => {
      abortRef.current?.abort();
    };
  }, []);

  const readContent = async () => {
    if (serverDisabled) return;
    abortRef.current?.abort();
    const controller = new AbortController();
    abortRef.current = controller;
    const seq = requestSeqRef.current + 1;
    requestSeqRef.current = seq;
    setOpen(true);
    setPreview({ status: "loading" });
    try {
      const data = await unwrap<ReadMCPResourceResp>(
        client.POST("/api/v1/mcp-servers/{id}/resources/read", {
          params: { path: { id: serverID } },
          body: { uri: resource.uri },
          signal: controller.signal,
        }),
      );
      if (requestSeqRef.current !== seq) return;
      setPreview({ status: "loaded", data });
    } catch (err) {
      if (controller.signal.aborted || requestSeqRef.current !== seq) return;
      const disabledConflict = err instanceof ApiError && err.status === 409;
      setPreview({ status: "error", error: err, disabledConflict });
    }
  };

  const toggle = () => {
    if (open) {
      requestSeqRef.current += 1;
      abortRef.current?.abort();
      abortRef.current = null;
      setOpen(false);
      setPreview(null);
      return;
    }
    void readContent();
  };

  const title = resource.title || resource.name;
  return (
    <div
      data-mcp-static-resource={resource.uri}
      className="grid min-w-0 gap-2.5 border-b border-border-subtle px-4 py-3 last:border-b-0"
    >
      <div className="flex flex-wrap items-start justify-between gap-2">
        <div className="grid min-w-0 flex-1 gap-1">
          <div className="flex flex-wrap items-center gap-1.5">
            <FileText className="size-3.5 shrink-0 text-muted-foreground" aria-hidden />
            <span className="text-sm font-medium text-foreground">{title}</span>
            {resource.mimeType && <Badge tone="neutral">{resource.mimeType}</Badge>}
          </div>
          <div className="flex min-w-0 items-center gap-1">
            <span className="min-w-0 truncate font-mono text-xs text-muted-foreground" title={resource.uri}>
              {resource.uri}
            </span>
            <CopyButton value={resource.uri} label={mcpText.resourceCopyURI} className="size-6 shrink-0" />
          </div>
          {resource.description && (
            <p className="text-xs leading-relaxed text-muted-foreground">{resource.description}</p>
          )}
        </div>
        <div className="flex shrink-0 items-center gap-1.5">
          <Button
            type="button"
            size="sm"
            variant="outline"
            disabled={serverDisabled && !open}
            title={serverDisabled ? mcpText.resourceServerOffNotice : undefined}
            aria-expanded={open}
            onClick={toggle}
          >
            {open ? mcpText.resourceCollapse : mcpText.resourceViewContent}
          </Button>
        </div>
      </div>
      {open && preview && (
        <MCPResourcePreview state={preview} onRetry={() => void readContent()} />
      )}
    </div>
  );
}

function ResourceTemplateRow({
  serverID,
  serverDisabled,
  template,
}: {
  serverID: string;
  serverDisabled: boolean;
  template: MCPResourceTemplate;
}) {
  useLocale();
  const parsed = useMemo(() => parseMCPURITemplate(template.uriTemplate), [template.uriTemplate]);
  const segments = useMemo(() => tokenizeURITemplate(template.uriTemplate), [template.uriTemplate]);
  const [open, setOpen] = useState(false);
  const [paramValues, setParamValues] = useState<Record<string, string>>({});
  const [rawURI, setRawURI] = useState(template.uriTemplate);
  const [preview, setPreview] = useState<ResourcePreviewState | null>(null);
  const abortRef = useRef<AbortController | null>(null);
  const requestSeqRef = useRef(0);

  useEffect(() => {
    return () => {
      abortRef.current?.abort();
    };
  }, []);

  const clearPreview = () => {
    requestSeqRef.current += 1;
    abortRef.current?.abort();
    abortRef.current = null;
    setPreview(null);
  };

  const allParamsFilled =
    parsed.mode === "params"
      ? parsed.params.every((p) => (paramValues[p.name] ?? "").trim().length > 0)
      : false;

  const trimmedRawURI = rawURI.trim();
  const rawDisallowed = parsed.mode === "raw" && isDisallowedResourceURI(trimmedRawURI);
  const resolvedURI =
    parsed.mode === "params"
      ? expandMCPURITemplate(template.uriTemplate, paramValues)
      : trimmedRawURI;
  const resolvedDisallowed = isDisallowedResourceURI(resolvedURI);

  const canRead =
    !serverDisabled &&
    !resolvedDisallowed &&
    (parsed.mode === "params" ? allParamsFilled : trimmedRawURI.length > 0);

  const readPreview = async () => {
    if (!canRead) return;
    abortRef.current?.abort();
    const controller = new AbortController();
    abortRef.current = controller;
    const seq = requestSeqRef.current + 1;
    requestSeqRef.current = seq;
    setPreview({ status: "loading" });
    try {
      const data = await unwrap<ReadMCPResourceResp>(
        client.POST("/api/v1/mcp-servers/{id}/resources/read", {
          params: { path: { id: serverID } },
          body: { uri: resolvedURI },
          signal: controller.signal,
        }),
      );
      if (requestSeqRef.current !== seq) return;
      setPreview({ status: "loaded", data });
    } catch (err) {
      if (controller.signal.aborted || requestSeqRef.current !== seq) return;
      const disabledConflict = err instanceof ApiError && err.status === 409;
      setPreview({ status: "error", error: err, disabledConflict });
    }
  };

  const toggleOpen = () => {
    if (open) {
      clearPreview();
      setOpen(false);
      return;
    }
    setOpen(true);
  };

  const title = template.title || template.name;

  return (
    <div
      data-mcp-resource-template={template.uriTemplate}
      className="grid min-w-0 gap-2.5 border-b border-border-subtle px-4 py-3 last:border-b-0"
    >
      <div className="flex flex-wrap items-start justify-between gap-2">
        <div className="grid min-w-0 flex-1 gap-1">
          <div className="flex flex-wrap items-center gap-1.5">
            <Layers className="size-3.5 shrink-0 text-muted-foreground" aria-hidden />
            <span className="text-sm font-medium text-foreground">{title}</span>
            {template.mimeType && <Badge tone="neutral">{template.mimeType}</Badge>}
          </div>
          <div className="flex min-w-0 items-center gap-1">
            <span className="min-w-0 truncate font-mono text-xs text-muted-foreground" title={template.uriTemplate}>
              {template.uriTemplate}
            </span>
            <CopyButton value={template.uriTemplate} label={mcpText.resourceCopyURI} className="size-6 shrink-0" />
          </div>
          {template.description && (
            <p className="text-xs leading-relaxed text-muted-foreground">{template.description}</p>
          )}
        </div>
        <div className="flex shrink-0 items-center gap-1.5">
          <Button
            type="button"
            size="sm"
            variant="outline"
            disabled={serverDisabled && !open}
            title={serverDisabled ? mcpText.resourceServerOffNotice : undefined}
            aria-expanded={open}
            onClick={toggleOpen}
          >
            {open ? <ChevronDown className="size-3.5" aria-hidden /> : <ChevronRight className="size-3.5" aria-hidden />}
            {open ? mcpText.resourceCollapse : mcpText.resourceEnterParams}
          </Button>
        </div>
      </div>

      {open && (
        <div className="grid min-w-0 gap-3 rounded-control border border-border-subtle bg-muted/20 p-3">
          {parsed.mode === "params" ? (
            <>
              <div className="grid gap-3">
                {parsed.params.map((param) => (
                  <Field key={param.name} label={<span className="font-mono text-xs">{param.name}</span>} required>
                    {(p) => (
                      <Input
                        {...p}
                        value={paramValues[param.name] ?? ""}
                        disabled={serverDisabled}
                        className="font-mono text-xs"
                        onChange={(e) => {
                          const nextVal = e.target.value;
                          setParamValues((prev) => ({ ...prev, [param.name]: nextVal }));
                          clearPreview();
                        }}
                      />
                    )}
                  </Field>
                ))}
              </div>
              <div className="grid gap-1">
                <span className="text-[11px] font-medium text-muted-foreground">
                  {mcpText.resourceResolvedURILabel}
                </span>
                <div
                  data-resolved-uri=""
                  className="rounded-control border border-border-subtle bg-background px-2.5 py-1.5 font-mono text-xs break-all text-foreground"
                >
                  {segments.map((seg, idx) => {
                    if (seg.kind === "literal") {
                      return <span key={idx}>{seg.text}</span>;
                    }
                    const raw = paramValues[seg.name] ?? "";
                    if (!raw.trim()) {
                      return (
                        <span
                          key={idx}
                          className="rounded-chip bg-warning-soft px-1 text-warning"
                        >
                          {seg.rawExpr}
                        </span>
                      );
                    }
                    return (
                      <span key={idx} className="font-medium text-foreground">
                        {expandMCPURITemplate(seg.rawExpr, paramValues)}
                      </span>
                    );
                  })}
                </div>
              </div>
            </>
          ) : (
            <Field
              label={mcpText.resourceFullURILabel}
              hint={mcpText.resourceComplexTemplateHint}
              error={rawDisallowed ? mcpText.resourceInvalidUIURIErr : undefined}
              required
            >
              {(p) => (
                <Input
                  {...p}
                  value={rawURI}
                  disabled={serverDisabled}
                  className="font-mono text-xs"
                  onChange={(e) => {
                    setRawURI(e.target.value);
                    clearPreview();
                  }}
                />
              )}
            </Field>
          )}

          <div className="flex flex-wrap items-center gap-2">
            <Button
              type="button"
              size="sm"
              disabled={!canRead || preview?.status === "loading"}
              loading={preview?.status === "loading"}
              onClick={() => void readPreview()}
            >
              {mcpText.resourceReadPreview}
            </Button>
            {serverDisabled ? (
              <span className="text-xs text-muted-foreground">{mcpText.resourceServerOffNotice}</span>
            ) : parsed.mode === "params" && !allParamsFilled ? (
              <span className="text-xs text-muted-foreground">{mcpText.resourceParamRequiredHint}</span>
            ) : resolvedDisallowed ? (
              <span role="alert" className="text-xs text-destructive">{mcpText.resourceInvalidUIURIErr}</span>
            ) : null}
          </div>

          {preview && (
            <MCPResourcePreview state={preview} onRetry={() => void readPreview()} />
          )}
        </div>
      )}
    </div>
  );
}

/**
 * MCPResourcesSection renders cached static resources and RFC 6570 resource templates
 * with on-demand inline preview when the MCP server advertises resource support.
 */
export function MCPResourcesSection({ detail }: { detail: MCPServerDetail }) {
  useLocale();
  if (!detail.resourcesSupported) {
    return (
      <Section title={mcpText.resourcesSectionTitle}>
        <p className="text-xs text-muted-foreground">{mcpText.resourcesNotSupported}</p>
      </Section>
    );
  }

  const serverDisabled = detail.mode === "disabled";
  const resources = detail.resources ?? [];
  const templates = detail.resourceTemplates ?? [];
  const empty = resources.length === 0 && templates.length === 0;

  return (
    <Section
      title={mcpText.resourcesSectionTitle}
      description={mcpText.resourcesFollowServerHint}
      actions={
        !empty ? (
          <Badge tone="neutral">
            {formatMessage(mcpText.resourcesCount, {
              resources: resources.length,
              templates: templates.length,
            })}
          </Badge>
        ) : undefined
      }
      className="overflow-hidden"
    >
      <div className="-m-4 grid min-w-0">
        {serverDisabled && (
          <div
            role="status"
            className="flex items-start gap-2 border-b border-border-subtle bg-warning-soft/70 px-4 py-2.5 text-xs text-warning"
          >
            <AlertTriangle className="mt-0.5 size-3.5 shrink-0" aria-hidden />
            <div className="grid gap-0.5">
              <span className="font-medium">{mcpText.resourceServerOffNotice}</span>
              <span>{mcpText.resourceServerOffHint}</span>
            </div>
          </div>
        )}

        {empty ? (
          <p className="px-4 py-6 text-xs text-muted-foreground">{mcpText.resourcesEmptyList}</p>
        ) : (
          <>
            {resources.length > 0 && (
              <div className="grid min-w-0">
                <div className="flex items-center justify-between border-b border-border-subtle bg-muted/30 px-4 py-2">
                  <h3 className="text-xs font-semibold text-foreground">{mcpText.resourcesStaticHeading}</h3>
                  <span className="tabular text-xs text-muted-foreground">{resources.length}</span>
                </div>
                {resources.map((resource) => (
                  <StaticResourceRow
                    key={resource.uri}
                    serverID={detail.id}
                    serverDisabled={serverDisabled}
                    resource={resource}
                  />
                ))}
              </div>
            )}

            {templates.length > 0 && (
              <div className={cn("grid min-w-0", resources.length > 0 && "border-t border-border")}>
                <div className="flex items-center justify-between border-b border-border-subtle bg-muted/30 px-4 py-2">
                  <h3 className="text-xs font-semibold text-foreground">{mcpText.resourcesTemplatesHeading}</h3>
                  <span className="tabular text-xs text-muted-foreground">{templates.length}</span>
                </div>
                {templates.map((template) => (
                  <ResourceTemplateRow
                    key={template.uriTemplate}
                    serverID={detail.id}
                    serverDisabled={serverDisabled}
                    template={template}
                  />
                ))}
              </div>
            )}
          </>
        )}
      </div>
    </Section>
  );
}
