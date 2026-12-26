import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Link, useNavigate } from "@tanstack/react-router";
import { AlertTriangle, CheckCircle2, RotateCw, XCircle } from "lucide-react";
import { useMemo, useRef, useState, type FormEvent } from "react";
import {
  computeStepStatuses,
  GuidedFormLayout,
  GuidedStep,
} from "@/components/automations/guided-form";
import { PageHeader } from "@/components/layout/page";
import { Button } from "@/components/ui/button";
import { DirtyLeaveDialog, useDirtyLeaveGuard } from "@/components/ui/dirty-leave-guard";
import { Badge, Spinner } from "@/components/ui/display";
import { Checkbox, Field, Input, NativeSelect, Textarea } from "@/components/ui/form";
import { client, errorMessage, unwrap, type MCPServer, type MCPServerDetail } from "@/lib/api";
import {
  isMCPMode,
  mcpKeys,
  mcpServersQuery,
  parseMCPImportJSON,
  type MCPImportCandidate,
  type MCPImportSkipReason,
  type MCPMode,
} from "@/lib/mcp";
import { formatMessage } from "@/locales/format-message";
import { mcpText } from "@/locales/mcp";
import { useLocale } from "@/locales/runtime";

type BatchRowOutcome =
  | {
      slug: string;
      name: string;
      url: string;
      status: "importing";
    }
  | {
      slug: string;
      name: string;
      url: string;
      serverID: string;
      status: "imported";
    }
  | {
      slug: string;
      name: string;
      url: string;
      serverID: string;
      lastError: string;
      status: "sync_failed";
    }
  | {
      slug: string;
      name: string;
      url: string;
      error: unknown;
      status: "failed";
    };

const ENV_VAR_PATTERN = /\$\{[^}]+\}/;

function normalizeImportURL(raw: string): string {
  const trimmed = raw.trim();
  if (!trimmed) return "";
  try {
    return new URL(trimmed).toString();
  } catch {
    return trimmed;
  }
}

function envValueKey(slug: string, url: string, headerName: string): string {
  return `${slug}\0${normalizeImportURL(url)}\0${headerName.toLowerCase()}`;
}

function isValidEnvReplacement(raw: string): boolean {
  const trimmed = raw.trim();
  return trimmed.length > 0 && !ENV_VAR_PATTERN.test(trimmed);
}

function skipReasonText(reason: MCPImportSkipReason, slug?: string): string {
  switch (reason) {
    case "stdio":
      return mcpText.importSkipStdio;
    case "sse":
      return mcpText.importSkipSSE;
    case "unsupported_type":
      return mcpText.importSkipUnsupportedType;
    case "missing_url":
      return mcpText.importSkipMissingURL;
    case "invalid_url":
      return mcpText.importSkipInvalidURL;
    case "invalid_slug":
      return mcpText.importSkipInvalidSlug;
    case "existing_slug":
      return formatMessage(mcpText.importSkipExistingSlug, { slug: slug ?? "" });
    case "duplicate_slug":
      return formatMessage(mcpText.importSkipDuplicateSlug, { slug: slug ?? "" });
    case "invalid_entry":
      return mcpText.importSkipInvalidEntry;
  }
}

export default function MCPImportPage() {
  useLocale();
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const serversQuery = useQuery(mcpServersQuery());

  const [jsonText, setJSONText] = useState("");
  const [checkedBySlug, setCheckedBySlug] = useState<Record<string, boolean>>({});
  const [modeBySlug, setModeBySlug] = useState<Record<string, MCPMode>>({});
  const [envValuesByKey, setEnvValuesByKey] = useState<Record<string, string>>({});
  const [batchResults, setBatchResults] = useState<Record<string, BatchRowOutcome>>({});
  const batchResultsRef = useRef<Record<string, BatchRowOutcome>>({});
  const [importing, setImporting] = useState(false);
  const [progress, setProgress] = useState<{ done: number; total: number } | null>(null);

  const dirty = jsonText.trim().length > 0;
  const leaveGuard = useDirtyLeaveGuard(dirty);

  const existingBySlug = useMemo(() => {
    const map = new Map<string, MCPServer>();
    for (const server of serversQuery.data ?? []) {
      map.set(server.slug, server);
    }
    return map;
  }, [serversQuery.data]);

  const existingSlugs = useMemo(() => new Set(existingBySlug.keys()), [existingBySlug]);

  const batchCreatedSlugs = useMemo(() => {
    const created = new Set<string>();
    for (const [slug, outcome] of Object.entries(batchResults)) {
      if (outcome.status === "imported" || outcome.status === "sync_failed") {
        created.add(slug);
      }
    }
    return created;
  }, [batchResults]);

  const parseExistingSlugs = useMemo(() => {
    if (batchCreatedSlugs.size === 0) return existingSlugs;
    const filtered = new Set<string>();
    for (const slug of existingSlugs) {
      if (!batchCreatedSlugs.has(slug)) {
        filtered.add(slug);
      }
    }
    return filtered;
  }, [existingSlugs, batchCreatedSlugs]);

  const parsed = useMemo(
    () => parseMCPImportJSON(jsonText, parseExistingSlugs),
    [jsonText, parseExistingSlugs],
  );

  const importable = parsed.ok ? parsed.importable : [];
  const skipped = parsed.ok ? parsed.skipped : [];

  const importableSlugs = useMemo(
    () => new Set(importable.map((item) => item.slug)),
    [importable],
  );

  const orphanedBatchOutcomes = useMemo(
    () =>
      Object.values(batchResults).filter(
        (entry) =>
          (entry.status === "imported" || entry.status === "sync_failed") &&
          !importableSlugs.has(entry.slug),
      ),
    [batchResults, importableSlugs],
  );

  const isChecked = (slug: string) => checkedBySlug[slug] ?? true;
  const getMode = (slug: string): MCPMode => modeBySlug[slug] ?? "on_demand";
  const getEnvValue = (slug: string, url: string, headerName: string): string =>
    envValuesByKey[envValueKey(slug, url, headerName)] ?? "";
  const isRowCreated = (slug: string) => {
    const st = batchResults[slug]?.status;
    return st === "imported" || st === "sync_failed";
  };

  const selectedCandidates = importable.filter(
    (item) => isChecked(item.slug) && !isRowCreated(item.slug),
  );

  const missingEnvItems = selectedCandidates.filter((item) =>
    item.envVarHeaders.some(
      (headerName) => !isValidEnvReplacement(getEnvValue(item.slug, item.url, headerName)),
    ),
  );

  const hasFailures = Object.values(batchResults).some(
    (s) => s.status === "sync_failed" || (s.status === "failed" && importableSlugs.has(s.slug)),
  );

  const canSubmit =
    parsed.ok &&
    selectedCandidates.length > 0 &&
    missingEnvItems.length === 0 &&
    !importing;

  const jsonError = !parsed.ok
    ? parsed.errorCode === "invalid_json"
      ? formatMessage(mcpText.importErrInvalidJSON, { line: parsed.errorLine ?? 1 })
      : parsed.errorCode === "missing_mcp_servers"
        ? mcpText.importErrMissingRoot
        : undefined
    : undefined;

  const runImport = async (targets: MCPImportCandidate[]) => {
    const validTargets = targets.filter((item) =>
      item.envVarHeaders.every((h) => isValidEnvReplacement(getEnvValue(item.slug, item.url, h))),
    );
    if (validTargets.length === 0 || importing) return;
    setImporting(true);
    setProgress({ done: 0, total: validTargets.length });
    let anyCreated = false;
    let currentBatch: Record<string, BatchRowOutcome> = Object.fromEntries(
      Object.entries(batchResultsRef.current).filter(
        ([, entry]) => entry.status !== "failed" || importableSlugs.has(entry.slug),
      ),
    );

    const commitBatch = (next: Record<string, BatchRowOutcome>) => {
      currentBatch = next;
      batchResultsRef.current = next;
      setBatchResults(next);
    };

    for (let i = 0; i < validTargets.length; i += 1) {
      const item = validTargets[i];
      commitBatch({
        ...currentBatch,
        [item.slug]: {
          slug: item.slug,
          name: item.name,
          url: item.url,
          status: "importing",
        },
      });
      const resolvedHeaders: Record<string, string> = {};
      for (const [hName, hVal] of Object.entries(item.headers)) {
        if (item.envVarHeaders.includes(hName)) {
          resolvedHeaders[hName] = getEnvValue(item.slug, item.url, hName).trim();
        } else {
          resolvedHeaders[hName] = hVal;
        }
      }

      try {
        const created = await unwrap<MCPServerDetail>(
          client.POST("/api/v1/mcp-servers", {
            body: {
              name: item.name,
              slug: item.slug,
              url: item.url,
              mode: getMode(item.slug),
              ...(Object.keys(resolvedHeaders).length > 0 ? { headers: resolvedHeaders } : {}),
              sync: true,
            },
          }),
        );
        anyCreated = true;
        const lastError = created.lastError?.trim() ?? "";
        commitBatch({
          ...currentBatch,
          [item.slug]: lastError
            ? {
                slug: item.slug,
                name: item.name,
                url: item.url,
                serverID: created.id,
                lastError,
                status: "sync_failed",
              }
            : {
                slug: item.slug,
                name: item.name,
                url: item.url,
                serverID: created.id,
                status: "imported",
              },
        });
      } catch (err) {
        commitBatch({
          ...currentBatch,
          [item.slug]: {
            slug: item.slug,
            name: item.name,
            url: item.url,
            error: err,
            status: "failed",
          },
        });
      }
      setProgress({ done: i + 1, total: validTargets.length });
    }

    setImporting(false);
    if (anyCreated) {
      void queryClient.invalidateQueries({ queryKey: mcpKeys.all() });
    }
    const remainingBlocking = Object.values(currentBatch).filter(
      (entry) =>
        entry.status === "sync_failed" ||
        (entry.status === "failed" && importableSlugs.has(entry.slug)),
    );
    const allClean =
      anyCreated &&
      remainingBlocking.length === 0 &&
      Object.values(currentBatch).some((entry) => entry.status === "imported");
    if (allClean) {
      leaveGuard.allowNextNavigation();
      void navigate({ to: "/ai/mcp", replace: true });
    }
  };

  const handleSubmit = (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    if (!canSubmit) return;
    void runImport(selectedCandidates);
  };

  const step1Done = parsed.ok && (importable.length > 0 || skipped.length > 0);
  const step2Done = canSubmit;
  const stepStatuses = computeStepStatuses([step1Done, step2Done]);

  const previewCard = (
    <div className="grid min-w-0 gap-3 rounded-card border bg-card p-3.5 text-xs">
      <div className="grid gap-1">
        <span className="font-medium text-foreground">
          {formatMessage(mcpText.importSummarySelected, { count: selectedCandidates.length })}
        </span>
        {parsed.ok && skipped.length > 0 && (
          <span className="text-muted-foreground">
            {formatMessage(mcpText.importSkippedHeading, { count: skipped.length })}
          </span>
        )}
      </div>

      {missingEnvItems.length > 0 && (
        <div
          role="status"
          className="flex items-start gap-2 rounded-control border border-warning/30 bg-warning-soft px-2.5 py-2 text-warning"
        >
          <AlertTriangle className="mt-0.5 size-3.5 shrink-0" aria-hidden />
          <span>{mcpText.importSummaryMissingValues}</span>
        </div>
      )}

      {importing && progress && (
        <div className="flex items-center gap-2 rounded-control border border-border-subtle bg-muted/30 px-2.5 py-2 text-muted-foreground">
          <Spinner className="size-3.5" />
          <span className="tabular">
            {formatMessage(mcpText.importProgress, { done: progress.done, total: progress.total })}
          </span>
        </div>
      )}

      {!importing && hasFailures && (
        <div
          role="alert"
          className="flex items-start gap-2 rounded-control border border-destructive/30 bg-destructive-soft px-2.5 py-2 text-destructive"
        >
          <AlertTriangle className="mt-0.5 size-3.5 shrink-0" aria-hidden />
          <span>{mcpText.importPartialFailureTitle}</span>
        </div>
      )}
    </div>
  );

  return (
    <div className="flex min-h-0 flex-1 flex-col overflow-hidden">
      <PageHeader
        title={mcpText.importPageTitle}
        crumbs={[{ label: mcpText.navTitle, link: { to: "/ai/mcp" } }]}
      />

      <GuidedFormLayout
        ariaLabel={mcpText.importPageTitle}
        title={mcpText.importPageTitle}
        description={mcpText.importPageDesc}
        previewAriaLabel={mcpText.importSummaryTitle}
        previewTitle={mcpText.importSummaryTitle}
        preview={previewCard}
        submitEnabled={canSubmit}
        onSubmit={handleSubmit}
        footer={
          <>
            <Button
              type="button"
              variant="outline"
              disabled={importing}
              onClick={() => void navigate({ to: "/ai/mcp" })}
            >
              {mcpText.deleteCancelButton}
            </Button>
            {missingEnvItems.length > 0 && (
              <span className="min-w-0 truncate text-xs text-warning">
                {mcpText.importSummaryMissingValues}
              </span>
            )}
            <div className="ml-auto flex items-center gap-2">
              <Button type="submit" disabled={!canSubmit} loading={importing}>
                {formatMessage(mcpText.importStartButton, { count: selectedCandidates.length })}
              </Button>
            </div>
          </>
        }
      >
        <GuidedStep
          step={1}
          title={mcpText.importStepPasteTitle}
          description={mcpText.importStepPasteDesc}
          status={stepStatuses[0]}
        >
          <Field
            label={mcpText.importJSONLabel}
            fieldKey="json"
            required
            hint={mcpText.importJSONHint}
            error={jsonError}
          >
            {(p) => (
              <Textarea
                {...p}
                value={jsonText}
                disabled={importing}
                placeholder={mcpText.importJSONPlaceholder}
                spellCheck={false}
                className="min-h-48 font-mono text-xs"
                onChange={(e) => setJSONText(e.target.value)}
              />
            )}
          </Field>
        </GuidedStep>

        <GuidedStep
          step={2}
          title={mcpText.importStepReviewTitle}
          description={mcpText.importStepReviewDesc}
          status={stepStatuses[1]}
          isLast
        >
          {!parsed.ok ? (
            <div className="rounded-card border border-dashed border-border bg-muted/20 px-4 py-6 text-xs text-muted-foreground">
              {mcpText.importEmptyPlaceholder}
            </div>
          ) : (
            <div className="grid min-w-0 gap-4">
              {importable.length === 0 && skipped.length > 0 && (
                <div className="rounded-card border border-border-subtle bg-muted/30 px-3.5 py-3 text-xs text-muted-foreground">
                  {mcpText.importAllSkippedNotice}
                </div>
              )}

              {importable.length > 0 && (
                <section className="grid gap-2">
                  <h3 className="text-xs font-semibold text-foreground">
                    {formatMessage(mcpText.importImportableHeading, { count: importable.length })}
                  </h3>
                  <div className="divide-y divide-border-subtle rounded-card border bg-card">
                    {importable.map((item) => {
                      const checked = isChecked(item.slug);
                      const mode = getMode(item.slug);
                      const outcome = batchResults[item.slug];
                      const alreadyCreated =
                        outcome?.status === "imported" || outcome?.status === "sync_failed";

                      return (
                        <div
                          key={item.slug}
                          data-import-candidate={item.slug}
                          className="grid gap-3 p-3.5"
                        >
                          <div className="flex flex-wrap items-start gap-3">
                            <Checkbox
                              aria-label={item.name}
                              checked={alreadyCreated ? true : checked}
                              disabled={importing || alreadyCreated}
                              onCheckedChange={(val) =>
                                setCheckedBySlug((prev) => ({
                                  ...prev,
                                  [item.slug]: val === true,
                                }))
                              }
                              className="mt-1"
                            />
                            <div className="grid min-w-0 flex-1 gap-0.5">
                              <div className="flex flex-wrap items-center gap-1.5">
                                <span className="text-sm font-medium text-foreground">{item.name}</span>
                                <span className="font-mono text-xs text-muted-foreground">{item.slug}</span>
                                {outcome?.status === "importing" && <Spinner className="size-3.5" />}
                                {outcome?.status === "imported" && (
                                  <Badge tone="success">
                                    <CheckCircle2 className="size-3" aria-hidden />
                                    {mcpText.importRowSuccess}
                                  </Badge>
                                )}
                                {outcome?.status === "sync_failed" && (
                                  <Badge tone="warning">{mcpText.importRowSyncFailed}</Badge>
                                )}
                                {outcome?.status === "failed" && (
                                  <Badge tone="danger">{mcpText.importRowFailed}</Badge>
                                )}
                              </div>
                              <span className="truncate font-mono text-xs text-muted-foreground" title={item.url}>
                                {item.url}
                              </span>
                            </div>

                            {!alreadyCreated && (
                              <div className="w-32 shrink-0">
                                <NativeSelect
                                  aria-label={`${item.name} ${mcpText.defaultAvailability}`}
                                  value={mode}
                                  disabled={importing || !checked}
                                  onChange={(e) => {
                                    const next = e.target.value;
                                    if (isMCPMode(next)) {
                                      setModeBySlug((prev) => ({ ...prev, [item.slug]: next }));
                                    }
                                  }}
                                >
                                  <option value="on_demand">{mcpText.modeOnDemand}</option>
                                  <option value="enabled">{mcpText.modeOn}</option>
                                  <option value="disabled">{mcpText.modeOff}</option>
                                </NativeSelect>
                              </div>
                            )}

                            {outcome?.status === "imported" && (
                              <div className="flex shrink-0 items-center gap-2 text-xs">
                                <Link
                                  to="/ai/mcp/$serverID"
                                  params={{ serverID: outcome.serverID }}
                                  className="font-medium text-primary hover:underline"
                                >
                                  {mcpText.manageServer}
                                </Link>
                              </div>
                            )}

                            {outcome?.status === "sync_failed" && (
                              <div className="flex shrink-0 items-center gap-2 text-xs">
                                <Link
                                  to="/ai/mcp/$serverID/edit"
                                  params={{ serverID: outcome.serverID }}
                                  className="font-medium text-primary hover:underline"
                                >
                                  {mcpText.editAction}
                                </Link>
                              </div>
                            )}
                          </div>

                          {outcome?.status === "sync_failed" && outcome.lastError && (
                            <div
                              role="status"
                              className="flex items-start gap-1.5 rounded-control border border-warning/30 bg-warning-soft/50 px-3 py-2 text-xs text-warning"
                            >
                              <AlertTriangle className="mt-0.5 size-3.5 shrink-0" aria-hidden />
                              <span className="wrap-anywhere">{outcome.lastError}</span>
                            </div>
                          )}

                          {item.envVarHeaders.length > 0 && !alreadyCreated && (
                            <div className="grid gap-2.5 rounded-control border border-warning/30 bg-warning-soft/50 p-3">
                              <div className="flex items-start gap-2 text-xs text-warning">
                                <AlertTriangle className="mt-0.5 size-3.5 shrink-0" aria-hidden />
                                <span>{mcpText.importEnvVarWarning}</span>
                              </div>
                              <div className="grid gap-2.5">
                                {item.envVarHeaders.map((headerName) => {
                                  const key = envValueKey(item.slug, item.url, headerName);
                                  const val = getEnvValue(item.slug, item.url, headerName);
                                  const hasResidualVar = ENV_VAR_PATTERN.test(val);
                                  return (
                                    <Field
                                      key={key}
                                      label={<span className="font-mono text-xs">{headerName}</span>}
                                      hint={hasResidualVar ? undefined : mcpText.importEnvVarFieldHint}
                                      error={hasResidualVar ? mcpText.importEnvVarFieldHint : undefined}
                                      required={checked}
                                    >
                                      {(p) => (
                                        <Input
                                          {...p}
                                          type="password"
                                          autoComplete="off"
                                          value={val}
                                          disabled={importing || !checked}
                                          placeholder={item.headers[headerName]}
                                          className="font-mono text-xs"
                                          onChange={(e) => {
                                            const nextVal = e.target.value;
                                            setEnvValuesByKey((prev) => ({
                                              ...prev,
                                              [key]: nextVal,
                                            }));
                                          }}
                                        />
                                      )}
                                    </Field>
                                  );
                                })}
                              </div>
                            </div>
                          )}

                          {outcome?.status === "failed" && (
                            <div
                              role="alert"
                              className="flex flex-wrap items-center justify-between gap-2 rounded-control border border-destructive/30 bg-destructive-soft px-3 py-2 text-xs text-destructive"
                            >
                              <div className="flex min-w-0 items-start gap-1.5">
                                <XCircle className="mt-0.5 size-3.5 shrink-0" aria-hidden />
                                <span className="wrap-anywhere">{errorMessage(outcome.error)}</span>
                              </div>
                              <Button
                                type="button"
                                size="sm"
                                variant="outline"
                                disabled={
                                  importing ||
                                  item.envVarHeaders.some(
                                    (h) => !isValidEnvReplacement(getEnvValue(item.slug, item.url, h)),
                                  )
                                }
                                onClick={() => void runImport([item])}
                              >
                                <RotateCw className="size-3.5" aria-hidden />
                                {mcpText.resourceRetry}
                              </Button>
                            </div>
                          )}
                        </div>
                      );
                    })}
                  </div>
                </section>
              )}

              {orphanedBatchOutcomes.length > 0 && (
                <section className="grid gap-2">
                  <div className="divide-y divide-border-subtle rounded-card border bg-card">
                    {orphanedBatchOutcomes.map((outcome) => (
                      <div
                        key={outcome.slug}
                        data-import-outcome={outcome.slug}
                        className="flex flex-wrap items-center justify-between gap-2 p-3 text-xs"
                      >
                        <div className="flex min-w-0 flex-wrap items-center gap-1.5">
                          <span className="font-medium text-foreground">{outcome.name}</span>
                          <span className="font-mono text-muted-foreground">{outcome.slug}</span>
                          {outcome.status === "imported" && (
                            <Badge tone="success">
                              <CheckCircle2 className="size-3" aria-hidden />
                              {mcpText.importRowSuccess}
                            </Badge>
                          )}
                          {outcome.status === "sync_failed" && (
                            <Badge tone="warning">{mcpText.importRowSyncFailed}</Badge>
                          )}
                        </div>
                        {outcome.status === "imported" && (
                          <Link
                            to="/ai/mcp/$serverID"
                            params={{ serverID: outcome.serverID }}
                            className="font-medium text-primary hover:underline"
                          >
                            {mcpText.manageServer}
                          </Link>
                        )}
                        {outcome.status === "sync_failed" && (
                          <Link
                            to="/ai/mcp/$serverID/edit"
                            params={{ serverID: outcome.serverID }}
                            className="font-medium text-primary hover:underline"
                          >
                            {mcpText.editAction}
                          </Link>
                        )}
                      </div>
                    ))}
                  </div>
                </section>
              )}

              {skipped.length > 0 && (
                <section className="grid gap-2">
                  <h3 className="text-xs font-semibold text-foreground">
                    {formatMessage(mcpText.importSkippedHeading, { count: skipped.length })}
                  </h3>
                  <ul className="divide-y divide-border-subtle rounded-card border bg-muted/20 text-xs">
                    {skipped.map((entry, idx) => {
                      const existingServer = entry.slug
                        ? existingBySlug.get(entry.slug)
                        : undefined;
                      return (
                        <li
                          key={`${entry.key}:${idx}`}
                          data-import-skipped={entry.key}
                          className="flex flex-wrap items-start justify-between gap-2 px-3.5 py-2.5"
                        >
                          <div className="grid min-w-0 gap-0.5">
                            <span className="font-mono font-medium text-foreground">{entry.key}</span>
                            <span className="text-muted-foreground">
                              {skipReasonText(entry.reason, entry.slug)}
                            </span>
                          </div>
                          {entry.reason === "existing_slug" && existingServer && (
                            <Link
                              to="/ai/mcp/$serverID"
                              params={{ serverID: existingServer.id }}
                              className="shrink-0 font-medium text-primary hover:underline"
                            >
                              {mcpText.manageServer}
                            </Link>
                          )}
                        </li>
                      );
                    })}
                  </ul>
                </section>
              )}
            </div>
          )}
        </GuidedStep>
      </GuidedFormLayout>

      <DirtyLeaveDialog
        open={leaveGuard.open}
        title={mcpText.discardFormTitle}
        description={mcpText.discardFormDesc}
        onConfirmLeave={leaveGuard.confirmLeave}
        onStay={leaveGuard.stay}
      />
    </div>
  );
}
