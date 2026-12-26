import { useQueryClient } from "@tanstack/react-query";
import { AlertTriangle, CheckCircle2, RefreshCw, Search, Server, XCircle } from "lucide-react";
import { useCallback, useEffect, useRef, useState } from "react";
import { toast } from "sonner";
import { Button } from "@/components/ui/button";
import { Dialog, DialogContent, DialogFooter, DialogHeader } from "@/components/ui/dialog";
import { Badge, Spinner } from "@/components/ui/display";
import { Checkbox, Field, Input, NativeSelect } from "@/components/ui/form";
import {
  client,
  errorMessage,
  unwrap,
  type DiscoverMagpieResp,
  type MagpieEndpoint,
  type MCPServerDetail,
} from "@/lib/api";
import { isMCPMode, mcpKeys, type MCPMode } from "@/lib/mcp";
import { formatMessage } from "@/locales/format-message";
import { mcpText } from "@/locales/mcp";
import { useLocale } from "@/locales/runtime";

type ImportRowStatus =
  | { state: "pending" }
  | { state: "imported"; serverID: string; syncFailed: boolean }
  | { state: "failed"; error: unknown };

export interface MagpieDialogProps {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  onImported?: () => void;
}

function normalizeGatewayURL(raw: string): string {
  const trimmed = raw.trim();
  if (!trimmed) return "";
  try {
    const parsed = new URL(trimmed);
    parsed.pathname = parsed.pathname.replace(/\/+$/, "");
    return parsed.toString().replace(/\/+$/, "");
  } catch {
    return trimmed.replace(/\/+$/, "");
  }
}

function collectEndpoints(resp: DiscoverMagpieResp | null): MagpieEndpoint[] {
  if (!resp) return [];
  const list: MagpieEndpoint[] = [];
  if (resp.servers) list.push(...resp.servers);
  if (resp.signedIn) list.push(...resp.signedIn);
  if (resp.mcpHub && resp.hub) list.push(resp.hub);
  return list;
}

/**
 * MagpieDialog discovers local or remote Magpie MCP endpoints via POST /api/v1/mcp-servers/discover-magpie
 * inside a single-column wide modal and imports selected endpoints sequentially.
 */
export function MagpieDialog({ open, onOpenChange, onImported }: MagpieDialogProps) {
  useLocale();
  const queryClient = useQueryClient();
  const [searching, setSearching] = useState(false);
  const [discoverError, setDiscoverError] = useState<unknown>(null);
  const [result, setResult] = useState<DiscoverMagpieResp | null>(null);
  const [baseURL, setBaseURL] = useState("");
  const [apiKey, setAPIKey] = useState("");
  const [verifiedKey, setVerifiedKey] = useState<{ baseURL: string; key: string } | null>(null);
  const [keyAttempted, setKeyAttempted] = useState(false);
  const [selectedSlugs, setSelectedSlugs] = useState<Record<string, boolean>>({});
  const [modes, setModes] = useState<Record<string, MCPMode>>({});
  const [importing, setImporting] = useState(false);
  const [rowStatus, setRowStatus] = useState<Record<string, ImportRowStatus>>({});
  const seqRef = useRef(0);

  const updateBaseURL = (nextURL: string) => {
    if (normalizeGatewayURL(baseURL) !== normalizeGatewayURL(nextURL)) {
      setAPIKey("");
      setVerifiedKey(null);
      setKeyAttempted(false);
    }
    setBaseURL(nextURL);
  };

  const runDiscover = useCallback(async (opts?: { baseURL?: string; apiKey?: string; submittedKey?: boolean }) => {
    const seq = seqRef.current + 1;
    seqRef.current = seq;
    const trimmedBaseURL = opts?.baseURL?.trim() ?? "";
    const trimmedKey = opts?.apiKey?.trim() ?? "";
    setSearching(true);
    setDiscoverError(null);
    setKeyAttempted(Boolean(opts?.submittedKey));
    try {
      const resp = await unwrap<DiscoverMagpieResp>(
        client.POST("/api/v1/mcp-servers/discover-magpie", {
          body: {
            ...(trimmedBaseURL ? { baseURL: trimmedBaseURL } : {}),
            ...(trimmedKey ? { apiKey: trimmedKey } : {}),
          },
        }),
      );
      if (seqRef.current !== seq) return;
      const resolvedBaseURL = resp.baseURL || trimmedBaseURL || "http://127.0.0.1:3425";
      const normalizedResolved = normalizeGatewayURL(resolvedBaseURL);
      setResult(resp);
      setBaseURL(resolvedBaseURL);
      if (resp.found && !resp.requiresKey) {
        if (trimmedKey) {
          setVerifiedKey({ baseURL: normalizedResolved, key: trimmedKey });
        } else {
          setVerifiedKey(null);
          setAPIKey("");
        }
      } else {
        setVerifiedKey(null);
        if (!resp.requiresKey || (trimmedBaseURL && normalizedResolved !== normalizeGatewayURL(trimmedBaseURL))) {
          setAPIKey("");
        }
      }
      const endpoints = collectEndpoints(resp);
      const nextSelected: Record<string, boolean> = {};
      const nextModes: Record<string, MCPMode> = {};
      for (const ep of endpoints) {
        nextModes[ep.slug] = isMCPMode(ep.suggestedMode) ? ep.suggestedMode : "on_demand";
        nextSelected[ep.slug] = false;
      }
      setSelectedSlugs(nextSelected);
      setModes(nextModes);
      setRowStatus({});
    } catch (err) {
      if (seqRef.current !== seq) return;
      setVerifiedKey(null);
      setDiscoverError(err);
    } finally {
      if (seqRef.current === seq) {
        setSearching(false);
      }
    }
  }, []);

  useEffect(() => {
    if (open) {
      setResult(null);
      setDiscoverError(null);
      setAPIKey("");
      setVerifiedKey(null);
      setKeyAttempted(false);
      setRowStatus({});
      void runDiscover();
    } else {
      seqRef.current += 1;
    }
  }, [open, runDiscover]);

  const endpoints = collectEndpoints(result);
  const isEndpointConnected = (ep: MagpieEndpoint) =>
    Boolean(ep.existingServerID) || rowStatus[ep.slug]?.state === "imported";

  const selectedEndpoints = endpoints.filter(
    (ep) => selectedSlugs[ep.slug] && !isEndpointConnected(ep),
  );
  const hubSelected = selectedEndpoints.some((ep) => ep.kind === "hub");
  const nonHubSelected = selectedEndpoints.some((ep) => ep.kind !== "hub");
  const showHubDuplicateWarning = hubSelected && nonHubSelected;

  const activeGatewayURL = normalizeGatewayURL(result?.baseURL || baseURL);
  const activeVerifiedKey =
    result?.found &&
    !result.requiresKey &&
    verifiedKey &&
    verifiedKey.baseURL === activeGatewayURL
      ? verifiedKey.key
      : undefined;

  const importSelected = async () => {
    if (selectedEndpoints.length === 0 || importing) return;
    setImporting(true);
    let anySucceeded = false;
    let allSucceeded = true;

    for (const ep of selectedEndpoints) {
      setRowStatus((prev) => ({ ...prev, [ep.slug]: { state: "pending" } }));
      try {
        const headers = activeVerifiedKey
          ? { Authorization: `Bearer ${activeVerifiedKey}` }
          : undefined;
        const created = await unwrap<MCPServerDetail>(
          client.POST("/api/v1/mcp-servers", {
            body: {
              name: ep.name,
              slug: ep.slug,
              description: ep.description || undefined,
              url: ep.url,
              mode: modes[ep.slug] ?? "on_demand",
              ...(headers ? { headers } : {}),
              sync: true,
            },
          }),
        );
        anySucceeded = true;
        setRowStatus((prev) => ({
          ...prev,
          [ep.slug]: {
            state: "imported",
            serverID: created.id,
            syncFailed: Boolean(created.lastError),
          },
        }));
        setSelectedSlugs((prev) => ({ ...prev, [ep.slug]: false }));
      } catch (err) {
        allSucceeded = false;
        setRowStatus((prev) => ({ ...prev, [ep.slug]: { state: "failed", error: err } }));
      }
    }

    setImporting(false);
    if (anySucceeded) {
      void queryClient.invalidateQueries({ queryKey: mcpKeys.all() });
      onImported?.();
    }
    if (allSucceeded && anySucceeded) {
      toast.success(mcpText.importRowSuccess);
      onOpenChange(false);
    }
  };

  const renderEndpointGroup = (title: string, items: MagpieEndpoint[]) => {
    if (items.length === 0) return null;
    return (
      <section className="grid gap-2">
        <div className="flex items-center justify-between">
          <h3 className="text-xs font-semibold text-foreground">{title}</h3>
          <span className="tabular text-xs text-muted-foreground">{items.length}</span>
        </div>
        <div className="divide-y divide-border-subtle rounded-card border bg-card">
          {items.map((ep) => {
            const connected = isEndpointConnected(ep);
            const status = rowStatus[ep.slug];
            const checked = !connected && Boolean(selectedSlugs[ep.slug]);
            const mode = modes[ep.slug] ?? "on_demand";
            return (
              <div key={ep.slug} className="grid gap-2 p-3">
                <div className="flex flex-wrap items-start gap-3">
                  <Checkbox
                    aria-label={ep.name}
                    checked={checked}
                    disabled={connected || importing}
                    onCheckedChange={(val) =>
                      setSelectedSlugs((prev) => ({ ...prev, [ep.slug]: val === true }))
                    }
                    className="mt-1"
                  />
                  <div className="grid min-w-0 flex-1 gap-0.5">
                    <div className="flex flex-wrap items-center gap-1.5">
                      <span className="text-sm font-medium text-foreground">{ep.name}</span>
                      <span className="font-mono text-xs text-muted-foreground">{ep.slug}</span>
                      {connected && (
                        <Badge tone="success">
                          <CheckCircle2 className="size-3" aria-hidden />
                          {mcpText.magpieAlreadyAdded}
                        </Badge>
                      )}
                      {status?.state === "pending" && <Spinner className="size-3.5" />}
                    </div>
                    <span className="truncate font-mono text-xs text-muted-foreground" title={ep.url}>
                      {ep.url}
                    </span>
                    {ep.description && (
                      <p className="text-xs text-muted-foreground">{ep.description}</p>
                    )}
                  </div>
                  {!connected && (
                    <div className="w-32 shrink-0">
                      <NativeSelect
                        aria-label={`${ep.name} ${mcpText.defaultAvailability}`}
                        value={mode}
                        disabled={importing}
                        onChange={(e) => {
                          const next = e.target.value;
                          if (isMCPMode(next)) {
                            setModes((prev) => ({ ...prev, [ep.slug]: next }));
                          }
                        }}
                      >
                        <option value="on_demand">{mcpText.modeOnDemand}</option>
                        <option value="enabled">{mcpText.modeOn}</option>
                        <option value="disabled">{mcpText.modeOff}</option>
                      </NativeSelect>
                    </div>
                  )}
                </div>

                {status?.state === "failed" && (
                  <div
                    role="alert"
                    className="flex items-start gap-1.5 rounded-control border border-destructive/30 bg-destructive-soft px-2.5 py-1.5 text-xs text-destructive"
                  >
                    <XCircle className="mt-0.5 size-3.5 shrink-0" aria-hidden />
                    <span className="wrap-anywhere">{errorMessage(status.error)}</span>
                  </div>
                )}
              </div>
            );
          })}
        </div>
      </section>
    );
  };

  return (
    <Dialog
      open={open}
      onOpenChange={(next) => {
        if (importing) return;
        onOpenChange(next);
      }}
    >
      <DialogContent wide className="max-w-readable">
        <DialogHeader title={mcpText.magpieModalTitle} description={mcpText.magpieModalDesc} />

        {searching ? (
          <div className="flex items-center justify-center gap-2 py-10 text-sm text-muted-foreground">
            <Spinner />
            <span>{mcpText.magpieSearching}</span>
          </div>
        ) : discoverError ? (
          <div className="grid gap-4">
            <div
              role="alert"
              className="rounded-card border border-destructive/30 bg-destructive-soft p-3 text-xs text-destructive wrap-anywhere"
            >
              {errorMessage(discoverError)}
            </div>
            <Field label={mcpText.magpieBaseURLLabel} hint={mcpText.magpieBaseURLHint} required>
              {(p) => (
                <Input
                  {...p}
                  value={baseURL}
                  placeholder={mcpText.magpieBaseURLPlaceholder}
                  className="font-mono"
                  onChange={(e) => updateBaseURL(e.target.value)}
                />
              )}
            </Field>
            <DialogFooter>
              <Button variant="outline" onClick={() => onOpenChange(false)}>
                {mcpText.deleteCancelButton}
              </Button>
              <Button onClick={() => void runDiscover({ baseURL })}>
                <RefreshCw className="size-3.5" aria-hidden />
                {mcpText.magpieRescanButton}
              </Button>
            </DialogFooter>
          </div>
        ) : result?.found && result.requiresKey ? (
          <form
            className="grid gap-4"
            onSubmit={(e) => {
              e.preventDefault();
              void runDiscover({ baseURL: result.baseURL || baseURL, apiKey, submittedKey: true });
            }}
          >
            <div className="flex items-start gap-2 rounded-card border border-warning/30 bg-warning-soft px-3 py-2.5 text-xs text-warning">
              <AlertTriangle className="mt-0.5 size-4 shrink-0" aria-hidden />
              <span>{mcpText.magpieRequiresKeyNotice}</span>
            </div>
            <Field
              label={mcpText.magpieAPIKeyLabel}
              hint={mcpText.magpieAPIKeyHint}
              error={keyAttempted ? mcpText.magpieKeyInvalidError : undefined}
              required
            >
              {(p) => (
                <Input
                  {...p}
                  type="password"
                  autoComplete="off"
                  value={apiKey}
                  placeholder={mcpText.magpieAPIKeyPlaceholder}
                  onChange={(e) => setAPIKey(e.target.value)}
                />
              )}
            </Field>
            <DialogFooter>
              <Button variant="outline" onClick={() => onOpenChange(false)}>
                {mcpText.deleteCancelButton}
              </Button>
              <Button type="submit" disabled={!apiKey.trim()}>
                {mcpText.magpieConnectButton}
              </Button>
            </DialogFooter>
          </form>
        ) : result && !result.found ? (
          <form
            className="grid gap-4"
            onSubmit={(e) => {
              e.preventDefault();
              void runDiscover({ baseURL });
            }}
          >
            <div className="grid gap-1 rounded-card border border-border-subtle bg-muted/30 p-3.5 text-xs">
              <div className="flex items-center gap-2 font-medium text-foreground">
                <Search className="size-4 text-muted-foreground" aria-hidden />
                <span>{mcpText.magpieNotFoundTitle}</span>
              </div>
              <p className="text-muted-foreground">{mcpText.magpieNotFoundDesc}</p>
              {result.error && (
                <p className="font-mono text-[11px] text-destructive wrap-anywhere">{result.error}</p>
              )}
            </div>
            <Field label={mcpText.magpieBaseURLLabel} hint={mcpText.magpieBaseURLHint} required>
              {(p) => (
                <Input
                  {...p}
                  value={baseURL}
                  placeholder={mcpText.magpieBaseURLPlaceholder}
                  className="font-mono"
                  onChange={(e) => updateBaseURL(e.target.value)}
                />
              )}
            </Field>
            <DialogFooter>
              <Button variant="outline" onClick={() => onOpenChange(false)}>
                {mcpText.deleteCancelButton}
              </Button>
              <Button type="submit" disabled={!baseURL.trim()}>
                <RefreshCw className="size-3.5" aria-hidden />
                {mcpText.magpieRescanButton}
              </Button>
            </DialogFooter>
          </form>
        ) : result?.found ? (
          <div className="grid gap-4">
            <div className="flex flex-wrap items-center justify-between gap-2 rounded-card border border-border-subtle bg-muted/30 px-3 py-2 text-xs">
              <div className="flex min-w-0 items-center gap-2">
                <Server className="size-3.5 shrink-0 text-muted-foreground" aria-hidden />
                <span className="truncate font-mono text-foreground">{result.baseURL}</span>
                {result.version && <Badge tone="neutral">{result.version}</Badge>}
              </div>
              <Button
                type="button"
                variant="ghost"
                size="sm"
                disabled={importing}
                onClick={() =>
                  void runDiscover({
                    baseURL: result.baseURL,
                    ...(activeVerifiedKey ? { apiKey: activeVerifiedKey } : {}),
                  })
                }
              >
                <RefreshCw className="size-3.5" aria-hidden />
                {mcpText.magpieRescanButton}
              </Button>
            </div>

            {showHubDuplicateWarning && (
              <div
                role="status"
                className="flex items-start gap-2 rounded-card border border-warning/30 bg-warning-soft px-3 py-2.5 text-xs text-warning"
              >
                <AlertTriangle className="mt-0.5 size-4 shrink-0" aria-hidden />
                <span>{mcpText.magpieHubDuplicateWarning}</span>
              </div>
            )}

            <div className="grid gap-4">
              {renderEndpointGroup(mcpText.magpieGroupBuiltin, result.servers ?? [])}
              {renderEndpointGroup(mcpText.magpieGroupSignedIn, result.signedIn ?? [])}
              {renderEndpointGroup(
                mcpText.magpieGroupHub,
                result.mcpHub && result.hub ? [result.hub] : [],
              )}
            </div>

            <DialogFooter>
              <Button variant="outline" disabled={importing} onClick={() => onOpenChange(false)}>
                {mcpText.deleteCancelButton}
              </Button>
              <Button
                disabled={selectedEndpoints.length === 0 || importing}
                loading={importing}
                onClick={() => void importSelected()}
              >
                {formatMessage(mcpText.magpieImportButton, { count: selectedEndpoints.length })}
              </Button>
            </DialogFooter>
          </div>
        ) : null}
      </DialogContent>
    </Dialog>
  );
}
