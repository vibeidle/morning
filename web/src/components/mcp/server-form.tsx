import { Link } from "@tanstack/react-router";
import { AlertTriangle, Plus, RotateCcw, Trash2 } from "lucide-react";
import { useMemo, useRef, useState, type FormEvent } from "react";
import {
  computeStepStatuses,
  GuidedFormLayout,
  GuidedStep,
  scheduleElementFocus,
  scheduleFirstInvalidFieldFocus,
} from "@/components/automations/guided-form";
import { MCPProbePanel } from "@/components/mcp/probe-panel";
import { Button } from "@/components/ui/button";
import { useNotifyDirty } from "@/components/ui/dirty-leave-guard";
import { Badge } from "@/components/ui/display";
import { Field, FormAdvancedSection, FormRow, Input, Textarea } from "@/components/ui/form";
import {
  ApiError,
  client,
  errorMessage,
  unwrap,
  type CreateMCPServerReq,
  type MCPServerDetail,
  type ProbeMCPServerReq,
  type UpdateMCPServerReq,
} from "@/lib/api";
import {
  formatMaskedHeaderDisplay,
  isForbiddenMCPHeaderName,
  isMCPMode,
  isValidMCPHeaderName,
  isValidMCPServerURL,
  isValidMCPSlug,
  MCP_DEFAULT_TIMEOUT_SECONDS,
  MCP_MAX_HEADERS,
  MCP_MAX_TIMEOUT_SECONDS,
  MCP_MIN_TIMEOUT_SECONDS,
  suggestMCPSlug,
  type MCPMode,
} from "@/lib/mcp";
import { cn } from "@/lib/utils";
import { formatMessage } from "@/locales/format-message";
import { mcpText } from "@/locales/mcp";
import { useLocale } from "@/locales/runtime";
import { shared } from "@/locales/shared";

interface HeaderRowState {
  id: string;
  name: string;
  value: string;
  savedMask?: string;
  origName?: string;
  replacing: boolean;
  boundURL: string;
  requiresReentry: boolean;
}

function normalizeURL(raw: string): string {
  return raw.trim();
}

function isRowPastedOriginalMask(
  row: HeaderRowState,
  urlChanged: boolean,
  originalMasksByName: ReadonlyMap<string, string>,
): boolean {
  if (!urlChanged) return false;
  const trimmedVal = row.value.trim();
  if (trimmedVal === "") return false;
  if (row.savedMask !== undefined && (row.value === row.savedMask || trimmedVal === row.savedMask.trim())) {
    return true;
  }
  const byNameMask = originalMasksByName.get(row.name.trim().toLowerCase());
  return byNameMask !== undefined && (row.value === byNameMask || trimmedVal === byNameMask.trim());
}

function isRowReentryBlocked(
  row: HeaderRowState,
  currentURL: string,
  urlChanged: boolean,
  originalMasksByName: ReadonlyMap<string, string>,
): boolean {
  if (isRowPastedOriginalMask(row, urlChanged, originalMasksByName)) return true;
  if (row.requiresReentry && row.value.trim() === "") return true;
  if (urlChanged && row.savedMask !== undefined) {
    if (!row.replacing || row.value.trim() === "" || row.boundURL !== currentURL) {
      return true;
    }
  }
  return false;
}

type FieldErrorCode =
  | { code: "name_required" }
  | { code: "slug_required" }
  | { code: "slug_invalid" }
  | { code: "slug_conflict" }
  | { code: "url_required" }
  | { code: "url_invalid" }
  | { code: "timeout_range" }
  | { code: "header_limit" }
  | { code: "header_name_invalid" }
  | { code: "header_forbidden"; name: string }
  | { code: "header_duplicate"; name: string }
  | { code: "header_reenter_required" };

function resolveFieldError(err: FieldErrorCode | undefined): string | undefined {
  if (!err) return undefined;
  switch (err.code) {
    case "name_required":
      return mcpText.errNameRequired;
    case "slug_required":
      return mcpText.errSlugRequired;
    case "slug_invalid":
      return mcpText.errSlugInvalid;
    case "slug_conflict":
      return mcpText.errSlugConflict;
    case "url_required":
      return mcpText.errURLRequired;
    case "url_invalid":
      return mcpText.errURLInvalid;
    case "timeout_range":
      return mcpText.errTimeoutRange;
    case "header_limit":
      return mcpText.errHeaderLimit;
    case "header_name_invalid":
      return mcpText.errHeaderNameInvalid;
    case "header_forbidden":
      return formatMessage(mcpText.errHeaderForbidden, { name: err.name });
    case "header_duplicate":
      return formatMessage(mcpText.errHeaderDuplicate, { name: err.name });
    case "header_reenter_required":
      return mcpText.errHeaderReenterRequired;
  }
}

function buildInitialHeaders(server?: MCPServerDetail): HeaderRowState[] {
  if (!server?.headers) return [];
  const boundURL = normalizeURL(server.url);
  return Object.entries(server.headers).map(([name, mask], idx) => ({
    id: `saved-${idx}-${name}`,
    name,
    value: "",
    savedMask: mask,
    origName: name,
    replacing: false,
    boundURL,
    requiresReentry: false,
  }));
}

function areHeadersUntouched(rows: HeaderRowState[], server?: MCPServerDetail): boolean {
  if (!server) return rows.length === 0;
  const initialEntries = Object.entries(server.headers ?? {});
  if (rows.length !== initialEntries.length) return false;
  for (let i = 0; i < initialEntries.length; i += 1) {
    const [origName, origMask] = initialEntries[i];
    const row = rows[i];
    if (
      row.origName !== origName ||
      row.name !== origName ||
      row.savedMask !== origMask ||
      row.replacing ||
      row.value !== ""
    ) {
      return false;
    }
  }
  return true;
}

export interface MCPServerFormProps {
  server?: MCPServerDetail;
  topNotice?: React.ReactNode;
  onDirtyChange?: (dirty: boolean) => void;
  onCancel: () => void;
  onSaved: (server: MCPServerDetail) => void;
}

/**
 * MCPServerForm implements the unified Create/Edit Streamable HTTP MCP Server guided form
 * with masked header handling, URL-change credential invalidation, and live ProbePanel.
 */
export function MCPServerForm({
  server,
  topNotice,
  onDirtyChange,
  onCancel,
  onSaved,
}: MCPServerFormProps) {
  useLocale();
  const isEdit = Boolean(server);
  const initialName = server?.name ?? "";
  const initialSlug = server?.slug ?? "";
  const initialDescription = server?.description ?? "";
  const initialURL = server?.url ?? "";
  const initialMode: MCPMode = server && isMCPMode(server.mode) ? server.mode : "on_demand";
  const initialTimeout = String(server?.timeoutSeconds ?? MCP_DEFAULT_TIMEOUT_SECONDS);

  const [name, setName] = useState(initialName);
  const [slug, setSlug] = useState(initialSlug);
  const [slugTouched, setSlugTouched] = useState(isEdit);
  const [description, setDescription] = useState(initialDescription);
  const [url, setURL] = useState(initialURL);
  const [headers, setHeaders] = useState<HeaderRowState[]>(() => buildInitialHeaders(server));
  const [mode, setMode] = useState<MCPMode>(initialMode);
  const [timeoutStr, setTimeoutStr] = useState(initialTimeout);
  const [advancedOpen, setAdvancedOpen] = useState(false);

  const [fieldErrors, setFieldErrors] = useState<Record<string, FieldErrorCode>>({});
  const [headerErrors, setHeaderErrors] = useState<Record<string, FieldErrorCode>>({});
  const [submitError, setSubmitError] = useState<unknown>(null);
  const [submitting, setSubmitting] = useState(false);

  const nextRowIDRef = useRef(0);
  const errorBannerRef = useRef<HTMLDivElement>(null);

  const trimmedURL = normalizeURL(url);
  const normalizedInitialURL = normalizeURL(initialURL);
  const urlChanged = isEdit && trimmedURL !== normalizedInitialURL;
  const headersUntouched = areHeadersUntouched(headers, server);
  const headersTouched = !headersUntouched;

  const originalMasksByName = useMemo(() => {
    const map = new Map<string, string>();
    for (const [k, v] of Object.entries(server?.headers ?? {})) {
      map.set(k.trim().toLowerCase(), v);
    }
    return map;
  }, [server]);

  const rowsNeedingReentry = useMemo(
    () => headers.filter((row) => isRowReentryBlocked(row, trimmedURL, urlChanged, originalMasksByName)),
    [headers, trimmedURL, urlChanged, originalMasksByName],
  );
  const hasSavedHeaders = useMemo(
    () => headers.some((row) => row.savedMask !== undefined),
    [headers],
  );
  const urlChangeBlocksActions = rowsNeedingReentry.length > 0;

  const dirty =
    name !== initialName ||
    (!isEdit && slug !== initialSlug) ||
    description !== initialDescription ||
    url !== initialURL ||
    headersTouched ||
    mode !== initialMode ||
    timeoutStr !== initialTimeout;

  useNotifyDirty(dirty, onDirtyChange);

  const updateName = (nextName: string) => {
    setName(nextName);
    setFieldErrors((prev) => {
      if (!prev.name && !prev.slug) return prev;
      const copy = { ...prev };
      delete copy.name;
      if (!slugTouched) delete copy.slug;
      return copy;
    });
    if (!isEdit && !slugTouched) {
      setSlug(suggestMCPSlug(nextName, url));
    }
  };

  const updateURL = (nextURL: string) => {
    const nextTrimmed = normalizeURL(nextURL);
    setURL(nextURL);
    setFieldErrors((prev) => {
      if (!prev.url) return prev;
      const copy = { ...prev };
      delete copy.url;
      return copy;
    });
    if (nextTrimmed !== trimmedURL) {
      const prevWasValidURL = isValidMCPServerURL(trimmedURL);
      const nextIsValidURL = isValidMCPServerURL(nextTrimmed);
      setHeaders((prev) =>
        prev.map((row) => {
          if (isEdit && row.savedMask !== undefined) {
            if (nextTrimmed === normalizedInitialURL && row.requiresReentry && row.value === "") {
              return {
                ...row,
                name: row.origName ?? row.name,
                value: "",
                replacing: false,
                boundURL: normalizedInitialURL,
                requiresReentry: false,
              };
            }
            if (nextTrimmed !== row.boundURL) {
              return {
                ...row,
                value: "",
                replacing: true,
                requiresReentry: true,
              };
            }
            return row;
          }
          if (row.value !== "") {
            const effectiveBound = row.boundURL || (prevWasValidURL ? trimmedURL : "");
            if (effectiveBound !== "" && nextTrimmed !== effectiveBound) {
              return {
                ...row,
                value: "",
                boundURL: "",
                requiresReentry: true,
              };
            }
            if (effectiveBound === "" && nextIsValidURL) {
              return {
                ...row,
                boundURL: nextTrimmed,
              };
            }
          }
          return row;
        }),
      );
      setHeaderErrors({});
    }
    if (!isEdit && !slugTouched && !name.trim()) {
      setSlug(suggestMCPSlug(name, nextURL));
    }
  };

  const restoreOriginalURL = () => {
    setURL(initialURL);
    setHeaders((prev) =>
      prev.map((row) => {
        if (row.savedMask !== undefined) {
          return {
            ...row,
            name: row.origName ?? row.name,
            value: "",
            replacing: false,
            boundURL: normalizedInitialURL,
            requiresReentry: false,
          };
        }
        if (row.value !== "" && row.boundURL !== "" && row.boundURL !== normalizedInitialURL) {
          return {
            ...row,
            value: "",
            requiresReentry: true,
          };
        }
        return row;
      }),
    );
    setHeaderErrors({});
  };

  const addHeaderRow = () => {
    if (headers.length >= MCP_MAX_HEADERS) return;
    nextRowIDRef.current += 1;
    setHeaders((prev) => [
      ...prev,
      {
        id: `new-${nextRowIDRef.current}`,
        name: "",
        value: "",
        replacing: true,
        boundURL: trimmedURL,
        requiresReentry: false,
      },
    ]);
  };

  const removeHeaderRow = (id: string) => {
    setHeaders((prev) => prev.filter((row) => row.id !== id));
    setHeaderErrors((prev) => {
      if (!prev[id]) return prev;
      const copy = { ...prev };
      delete copy[id];
      return copy;
    });
  };

  const buildHeadersPayload = (): Record<string, string> => {
    const map: Record<string, string> = {};
    for (const row of headers) {
      const headerName = row.name.trim();
      if (!headerName) continue;
      if (!urlChanged && row.savedMask !== undefined && !row.replacing) {
        map[headerName] = row.savedMask;
      } else {
        map[headerName] = row.value;
      }
    }
    return map;
  };

  const parsedTimeout = Number.parseInt(timeoutStr.trim(), 10);
  const timeoutValid =
    timeoutStr.trim() === "" ||
    (Number.isInteger(parsedTimeout) &&
      String(parsedTimeout) === timeoutStr.trim() &&
      parsedTimeout >= MCP_MIN_TIMEOUT_SECONDS &&
      parsedTimeout <= MCP_MAX_TIMEOUT_SECONDS);
  const effectiveTimeout =
    timeoutStr.trim() === ""
      ? MCP_DEFAULT_TIMEOUT_SECONDS
      : Number.isFinite(parsedTimeout)
        ? parsedTimeout
        : MCP_DEFAULT_TIMEOUT_SECONDS;

  const validateHeaders = (): Record<string, FieldErrorCode> => {
    const errors: Record<string, FieldErrorCode> = {};
    const seen = new Set<string>();
    for (const row of headers) {
      const hName = row.name.trim();
      if (!hName) {
        if (row.value.trim() !== "" || row.savedMask !== undefined) {
          errors[row.id] = { code: "header_name_invalid" };
        }
        continue;
      }
      if (!isValidMCPHeaderName(hName)) {
        errors[row.id] = { code: "header_name_invalid" };
        continue;
      }
      if (isForbiddenMCPHeaderName(hName)) {
        errors[row.id] = { code: "header_forbidden", name: hName };
        continue;
      }
      const lower = hName.toLowerCase();
      if (seen.has(lower)) {
        errors[row.id] = { code: "header_duplicate", name: hName };
        continue;
      }
      seen.add(lower);
      if (isRowReentryBlocked(row, trimmedURL, urlChanged, originalMasksByName)) {
        errors[row.id] = { code: "header_reenter_required" };
      }
    }
    return errors;
  };

  const connectionKey = useMemo(
    () =>
      JSON.stringify({
        url: trimmedURL,
        timeout: effectiveTimeout,
        headers: headers.map((row) => ({
          name: row.name.trim(),
          replacing: row.replacing,
          value: row.value,
          savedMask: urlChanged ? "" : row.savedMask ?? "",
        })),
      }),
    [trimmedURL, effectiveTimeout, headers, urlChanged],
  );

  const canProbe =
    isValidMCPServerURL(trimmedURL) &&
    !urlChangeBlocksActions &&
    Object.keys(validateHeaders()).length === 0 &&
    timeoutValid;

  const buildProbeRequest = (): ProbeMCPServerReq => {
    if (isEdit && server) {
      const req: ProbeMCPServerReq = { id: server.id };
      if (urlChanged) req.url = trimmedURL;
      if (headersTouched || urlChanged) {
        req.headers = buildHeadersPayload();
      }
      if (effectiveTimeout !== server.timeoutSeconds) {
        req.timeoutSeconds = effectiveTimeout;
      }
      return req;
    }
    const payloadHeaders = buildHeadersPayload();
    return {
      url: trimmedURL,
      ...(Object.keys(payloadHeaders).length > 0 ? { headers: payloadHeaders } : {}),
      timeoutSeconds: effectiveTimeout,
    };
  };

  const handleSubmit = async (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    const form = event.currentTarget;
    setSubmitError(null);

    const nextFieldErrors: Record<string, FieldErrorCode> = {};
    const trimmedName = name.trim();
    const trimmedSlug = slug.trim();

    if (!trimmedName) {
      nextFieldErrors.name = { code: "name_required" };
    }
    if (!isEdit) {
      if (!trimmedSlug) {
        nextFieldErrors.slug = { code: "slug_required" };
      } else if (!isValidMCPSlug(trimmedSlug)) {
        nextFieldErrors.slug = { code: "slug_invalid" };
      }
    }
    if (!trimmedURL) {
      nextFieldErrors.url = { code: "url_required" };
    } else if (!isValidMCPServerURL(trimmedURL)) {
      nextFieldErrors.url = { code: "url_invalid" };
    }
    if (headers.length > MCP_MAX_HEADERS) {
      nextFieldErrors.headers = { code: "header_limit" };
    }
    const nextHeaderErrors = validateHeaders();
    if (!timeoutValid) {
      nextFieldErrors.timeoutSeconds = { code: "timeout_range" };
    }

    setFieldErrors(nextFieldErrors);
    setHeaderErrors(nextHeaderErrors);

    const invalidKeys = [
      ...Object.keys(nextFieldErrors),
      ...Object.keys(nextHeaderErrors).map((id) => `header-${id}`),
    ];
    if (invalidKeys.length > 0) {
      if (nextFieldErrors.timeoutSeconds) {
        setAdvancedOpen(true);
      }
      scheduleFirstInvalidFieldFocus(form, invalidKeys);
      return;
    }

    setSubmitting(true);
    try {
      if (!isEdit) {
        const payloadHeaders = buildHeadersPayload();
        const body: CreateMCPServerReq = {
          name: trimmedName,
          slug: trimmedSlug,
          ...(description.trim() ? { description: description.trim() } : {}),
          url: trimmedURL,
          ...(Object.keys(payloadHeaders).length > 0 ? { headers: payloadHeaders } : {}),
          mode,
          timeoutSeconds: effectiveTimeout,
          sync: true,
        };
        const created = await unwrap<MCPServerDetail>(
          client.POST("/api/v1/mcp-servers", { body }),
        );
        onSaved(created);
        return;
      }

      if (!server) return;
      const patch: UpdateMCPServerReq = {};
      if (trimmedName !== server.name) patch.name = trimmedName;
      if (description.trim() !== (server.description ?? "")) {
        patch.description = description.trim();
      }
      if (urlChanged) patch.url = trimmedURL;
      if (headersTouched || urlChanged) {
        patch.headers = buildHeadersPayload();
      }
      if (mode !== server.mode) patch.mode = mode;
      if (effectiveTimeout !== server.timeoutSeconds) {
        patch.timeoutSeconds = effectiveTimeout;
      }

      let updated = server;
      if (Object.keys(patch).length > 0) {
        updated = await unwrap<MCPServerDetail>(
          client.PUT("/api/v1/mcp-servers/{id}", {
            params: { path: { id: server.id } },
            body: patch,
          }),
        );
      }
      if (urlChanged || headersTouched) {
        try {
          updated = await unwrap<MCPServerDetail>(
            client.POST("/api/v1/mcp-servers/{id}/sync", {
              params: { path: { id: server.id } },
            }),
          );
        } catch {
          void 0;
        }
      }
      onSaved(updated);
    } catch (err) {
      if (!isEdit && err instanceof ApiError && err.status === 409) {
        setFieldErrors((prev) => ({ ...prev, slug: { code: "slug_conflict" } }));
        scheduleFirstInvalidFieldFocus(form, ["slug"]);
      } else {
        setSubmitError(err);
        scheduleElementFocus(errorBannerRef);
      }
    } finally {
      setSubmitting(false);
    }
  };

  const step1Done =
    name.trim().length > 0 && (isEdit || isValidMCPSlug(slug.trim()));
  const step2Done =
    isValidMCPServerURL(trimmedURL) && !urlChangeBlocksActions;
  const stepStatuses = computeStepStatuses([step1Done, step2Done, true]);

  const missingSummary = !name.trim()
    ? mcpText.errNameRequired
    : !isEdit && !isValidMCPSlug(slug.trim())
      ? mcpText.errSlugRequired
      : !trimmedURL
        ? mcpText.errURLRequired
        : urlChangeBlocksActions
          ? mcpText.urlChangedBlockedReason
          : undefined;

  const modeOptions: { value: MCPMode; label: string; desc: string }[] = [
    { value: "on_demand", label: mcpText.modeOnDemand, desc: mcpText.modeOnDemandDesc },
    { value: "enabled", label: mcpText.modeOn, desc: mcpText.modeOnDesc },
    { value: "disabled", label: mcpText.modeOff, desc: mcpText.modeOffDesc },
  ];

  return (
    <GuidedFormLayout
      ariaLabel={mcpText.formAriaLabel}
      title={isEdit ? mcpText.editServerTitle : mcpText.newServerTitle}
      previewAriaLabel={mcpText.probeTitle}
      previewTitle={mcpText.probeTitle}
      submitEnabled={!submitting && !urlChangeBlocksActions}
      onSubmit={(e) => void handleSubmit(e)}
      preview={
        <MCPProbePanel
          serverID={server?.id}
          buildRequest={buildProbeRequest}
          canProbe={canProbe}
          blockedReason={urlChangeBlocksActions ? mcpText.urlChangedBlockedReason : undefined}
          connectionKey={connectionKey}
        />
      }
      footer={
        <>
          <Button type="button" variant="outline" disabled={submitting} onClick={onCancel}>
            {mcpText.deleteCancelButton}
          </Button>
          {missingSummary && (
            <span className="min-w-0 truncate text-xs text-muted-foreground">
              {missingSummary}
            </span>
          )}
          <div className="ml-auto flex items-center gap-2">
            <Button
              type="submit"
              disabled={submitting || urlChangeBlocksActions}
              loading={submitting}
            >
              {isEdit ? mcpText.saveServerButton : mcpText.createServerButton}
            </Button>
          </div>
        </>
      }
    >
      {topNotice && <div className="mb-5">{topNotice}</div>}

      <GuidedStep
        step={1}
        title={mcpText.stepIdentityTitle}
        description={mcpText.stepIdentityDesc}
        status={stepStatuses[0]}
      >
        <FormRow cols={2}>
          <Field
            label={mcpText.fieldNameLabel}
            fieldKey="name"
            required
            error={resolveFieldError(fieldErrors.name)}
          >
            {(p) => (
              <Input
                {...p}
                value={name}
                disabled={submitting}
                placeholder={mcpText.fieldNamePlaceholder}
                onChange={(e) => updateName(e.target.value)}
              />
            )}
          </Field>
          <Field
            label={mcpText.fieldSlugLabel}
            fieldKey="slug"
            required
            hint={mcpText.fieldSlugHint}
            error={resolveFieldError(fieldErrors.slug)}
          >
            {(p) => (
              <Input
                {...p}
                value={slug}
                disabled={isEdit || submitting}
                readOnly={isEdit}
                placeholder={mcpText.fieldSlugPlaceholder}
                className="font-mono"
                onChange={(e) => {
                  setSlugTouched(true);
                  setSlug(e.target.value);
                  setFieldErrors((prev) => {
                    if (!prev.slug) return prev;
                    const copy = { ...prev };
                    delete copy.slug;
                    return copy;
                  });
                }}
              />
            )}
          </Field>
        </FormRow>

        <Field
          label={mcpText.fieldDescriptionLabel}
          fieldKey="description"
          hint={mcpText.fieldDescriptionHint}
        >
          {(p) => (
            <Textarea
              {...p}
              rows={2}
              value={description}
              disabled={submitting}
              placeholder={mcpText.fieldDescriptionPlaceholder}
              className="min-h-16"
              onChange={(e) => setDescription(e.target.value)}
            />
          )}
        </Field>
      </GuidedStep>

      <GuidedStep
        step={2}
        title={mcpText.stepConnectionTitle}
        description={mcpText.stepConnectionDesc}
        status={stepStatuses[1]}
      >
        <Field
          label={mcpText.fieldURLLabel}
          fieldKey="url"
          required
          hint={mcpText.fieldURLHint}
          error={resolveFieldError(fieldErrors.url)}
        >
          {(p) => (
            <Input
              {...p}
              value={url}
              disabled={submitting}
              placeholder={mcpText.fieldURLPlaceholder}
              className="font-mono"
              onChange={(e) => updateURL(e.target.value)}
            />
          )}
        </Field>

        {urlChanged && (hasSavedHeaders || rowsNeedingReentry.length > 0) && (
          <div
            role="alert"
            data-url-changed-warning=""
            className="flex flex-wrap items-center justify-between gap-2 rounded-card border border-warning/40 bg-warning-soft px-3.5 py-2.5 text-xs text-warning"
          >
            <div className="flex min-w-0 items-start gap-2">
              <AlertTriangle className="mt-0.5 size-4 shrink-0" aria-hidden />
              <span>{mcpText.urlChangedWarning}</span>
            </div>
            <Button
              type="button"
              size="sm"
              variant="outline"
              disabled={submitting}
              onClick={restoreOriginalURL}
            >
              <RotateCcw className="size-3.5" aria-hidden />
              {mcpText.urlChangedRestoreButton}
            </Button>
          </div>
        )}

        <div
          role="group"
          aria-label={mcpText.fieldHeadersLabel}
          data-field="headers"
          className="grid min-w-0 gap-2.5"
        >
          <div className="flex items-center justify-between gap-2">
            <span className="text-sm font-medium text-foreground">{mcpText.fieldHeadersLabel}</span>
            <Button
              type="button"
              size="sm"
              variant="outline"
              disabled={submitting || headers.length >= MCP_MAX_HEADERS}
              onClick={addHeaderRow}
            >
              <Plus className="size-3.5" aria-hidden />
              {mcpText.headerAddButton}
            </Button>
          </div>

          {headers.length > 0 && (
            <div className="grid min-w-0 gap-2.5 overflow-hidden">
              {headers.map((row) => {
                const isSavedMasked = !urlChanged && row.savedMask !== undefined && !row.replacing;
                const mustReenter = isRowReentryBlocked(row, trimmedURL, urlChanged, originalMasksByName);
                const rowError = headerErrors[row.id];
                const effectiveError = rowError
                  ? resolveFieldError(rowError)
                  : mustReenter
                    ? mcpText.errHeaderReenterRequired
                    : undefined;

                return (
                  <div
                    key={row.id}
                    data-field={`header-${row.id}`}
                    data-header-row={row.name || row.id}
                    className="grid min-w-0 gap-1.5 overflow-hidden rounded-card border border-border-subtle bg-card/70 p-2.5"
                  >
                    <div className="flex min-w-0 flex-wrap items-center gap-2">
                      <Input
                        aria-label={mcpText.fieldHeaderNamePlaceholder}
                        value={row.name}
                        disabled={submitting}
                        placeholder={mcpText.fieldHeaderNamePlaceholder}
                        className="min-w-0 flex-1 basis-36 font-mono text-xs"
                        onChange={(e) => {
                          const nextName = e.target.value;
                          setHeaders((prev) =>
                            prev.map((item) =>
                              item.id === row.id
                                ? {
                                    ...item,
                                    name: nextName,
                                    replacing:
                                      item.savedMask !== undefined && nextName !== item.origName
                                        ? true
                                        : item.replacing,
                                  }
                                : item,
                            ),
                          );
                          setHeaderErrors((prev) => {
                            if (!prev[row.id]) return prev;
                            const copy = { ...prev };
                            delete copy[row.id];
                            return copy;
                          });
                        }}
                      />

                      {isSavedMasked ? (
                        <div className="flex h-8 min-w-0 flex-[1.4] basis-44 items-center justify-between gap-2 overflow-hidden rounded-control border border-border-subtle bg-muted/40 px-2.5">
                          <span
                            data-masked-header-display=""
                            title={mcpText.headerSavedValueTitle}
                            className="min-w-0 truncate font-mono text-xs text-muted-foreground"
                          >
                            {formatMaskedHeaderDisplay(row.savedMask ?? "")}
                          </span>
                          <div className="flex shrink-0 items-center gap-1.5">
                            <Badge tone="neutral">{mcpText.headerSavedBadge}</Badge>
                            <Button
                              type="button"
                              size="sm"
                              variant="ghost"
                              disabled={submitting}
                              className="h-6 px-2 text-xs"
                              onClick={() =>
                                setHeaders((prev) =>
                                  prev.map((item) =>
                                    item.id === row.id
                                      ? {
                                          ...item,
                                          replacing: true,
                                          value: "",
                                          boundURL: trimmedURL,
                                          requiresReentry: false,
                                        }
                                      : item,
                                  ),
                                )
                              }
                            >
                              {mcpText.headerReplaceButton}
                            </Button>
                          </div>
                        </div>
                      ) : (
                        <Input
                          type="password"
                          autoComplete="off"
                          aria-label={`${row.name || mcpText.fieldHeadersLabel} ${mcpText.fieldHeaderValuePlaceholder}`}
                          aria-invalid={effectiveError ? true : undefined}
                          value={row.value}
                          disabled={submitting}
                          placeholder={mcpText.fieldHeaderValuePlaceholder}
                          className="min-w-0 flex-[1.4] basis-44 font-mono text-xs"
                          onChange={(e) => {
                            const nextVal = e.target.value;
                            setHeaders((prev) =>
                              prev.map((item) =>
                                item.id === row.id
                                  ? {
                                      ...item,
                                      replacing: true,
                                      value: nextVal,
                                      boundURL: trimmedURL,
                                      requiresReentry: item.requiresReentry
                                        ? nextVal.trim() === ""
                                        : false,
                                    }
                                  : item,
                              ),
                            );
                            setHeaderErrors((prev) => {
                              if (!prev[row.id]) return prev;
                              const copy = { ...prev };
                              delete copy[row.id];
                              return copy;
                            });
                          }}
                        />
                      )}

                      <Button
                        type="button"
                        variant="ghost"
                        size="icon-sm"
                        disabled={submitting}
                        aria-label={mcpText.headerRemoveButton}
                        title={mcpText.headerRemoveButton}
                        className="shrink-0"
                        onClick={() => removeHeaderRow(row.id)}
                      >
                        <Trash2 className="size-3.5" aria-hidden />
                      </Button>
                    </div>

                    {effectiveError && (
                      <p role="alert" className="text-xs text-destructive">
                        {effectiveError}
                      </p>
                    )}
                  </div>
                );
              })}
            </div>
          )}

          <p className="text-xs text-muted-foreground">{mcpText.fieldHeadersHint}</p>
          {fieldErrors.headers && (
            <p role="alert" className="text-xs text-destructive">
              {resolveFieldError(fieldErrors.headers)}
            </p>
          )}
        </div>
      </GuidedStep>

      <GuidedStep
        step={3}
        title={mcpText.stepAvailabilityTitle}
        description={mcpText.stepAvailabilityDesc}
        status={stepStatuses[2]}
        isLast
      >
        <div
          role="radiogroup"
          aria-label={mcpText.defaultAvailability}
          className="grid gap-2.5"
        >
          {modeOptions.map((opt) => {
            const selected = mode === opt.value;
            return (
              <button
                key={opt.value}
                type="button"
                role="radio"
                aria-checked={selected}
                disabled={submitting}
                onClick={() => setMode(opt.value)}
                className={cn(
                  "grid gap-1 rounded-card border p-3 text-left transition-colors outline-none focus-visible:ring-2 focus-visible:ring-ring disabled:opacity-50",
                  selected
                    ? "border-primary bg-primary-soft/50"
                    : "border-border bg-card hover:bg-hover/60",
                )}
              >
                <span className="flex items-center gap-2 text-sm font-medium text-foreground">
                  <span
                    aria-hidden
                    className={cn(
                      "flex size-4 shrink-0 items-center justify-center rounded-full border",
                      selected ? "border-primary" : "border-input",
                    )}
                  >
                    {selected && <span className="size-2 rounded-full bg-primary" />}
                  </span>
                  {opt.label}
                </span>
                <span className="pl-6 text-xs leading-relaxed text-muted-foreground">
                  {opt.desc}
                </span>
              </button>
            );
          })}
        </div>

        <p className="text-xs text-muted-foreground">{mcpText.modeHintPermission}</p>

        {isEdit && server && server.toolOverrideCount > 0 && (
          <div className="flex flex-wrap items-center justify-between gap-2 rounded-control border border-border-subtle bg-muted/30 px-3 py-2 text-xs text-muted-foreground">
            <span>
              {formatMessage(mcpText.editModeOverridesNote, { count: server.toolOverrideCount })}
            </span>
            <Link
              to="/ai/mcp/$serverID"
              params={{ serverID: server.id }}
              className="font-medium text-primary hover:underline"
            >
              {mcpText.manageServer}
            </Link>
          </div>
        )}

        <FormAdvancedSection
          title={mcpText.advancedTitle}
          summary={formatMessage(mcpText.advancedTimeoutSummary, { seconds: effectiveTimeout })}
          open={advancedOpen}
          onOpenChange={setAdvancedOpen}
        >
          <Field
            label={mcpText.fieldTimeoutLabel}
            fieldKey="timeoutSeconds"
            hint={mcpText.fieldTimeoutHint}
            error={resolveFieldError(fieldErrors.timeoutSeconds)}
          >
            {(p) => (
              <Input
                {...p}
                type="number"
                min={MCP_MIN_TIMEOUT_SECONDS}
                max={MCP_MAX_TIMEOUT_SECONDS}
                value={timeoutStr}
                disabled={submitting}
                className="max-w-40 font-mono"
                onChange={(e) => {
                  setTimeoutStr(e.target.value);
                  setFieldErrors((prev) => {
                    if (!prev.timeoutSeconds) return prev;
                    const copy = { ...prev };
                    delete copy.timeoutSeconds;
                    return copy;
                  });
                }}
              />
            )}
          </Field>
        </FormAdvancedSection>

        {submitError !== null && (
          <div
            ref={errorBannerRef}
            tabIndex={-1}
            role="alert"
            className="rounded-card border border-destructive/30 bg-destructive-soft px-3.5 py-2.5 text-xs text-destructive outline-none wrap-anywhere"
          >
            {errorMessage(submitError) || shared.statusError}
          </div>
        )}
      </GuidedStep>
    </GuidedFormLayout>
  );
}
