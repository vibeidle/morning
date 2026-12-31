import { useEffect, useMemo, useRef, useState } from "react";
import { ArrowDown, ArrowUp, Check, GripVertical, Merge, MoreHorizontal, Plus, Trash2 } from "lucide-react";
import { toast } from "sonner";
import { Button } from "@/components/ui/button";
import { Field, Input, Switch, Textarea } from "@/components/ui/form";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
  Popover,
  PopoverContent,
  PopoverTrigger,
} from "@/components/ui/menu";
import { ApiError, client, errorMessage } from "@/lib/api";
import {
  admitFieldImpact,
  colors,
  completeOptions,
  fieldRequest,
  normalizeSchemaName,
  optionKind,
  previewField,
  primaryEligible,
  resolveOptionColorIndex,
  type Change,
  type Config,
  type FieldPatch,
  type Impact,
  type Kind,
  type OptionOp,
} from "@/lib/workspace-fields";
import { readRowsWindow, readStats, sameCell, type FieldInfo, type Table, type View } from "@/lib/workspace-rows";
import { rawResponse, unwrapWorkspace } from "@/lib/workspace-values";
import type { Problem, Receipt } from "@/lib/workspace";
import { formatMessage } from "@/locales/format-message";
import { LocalizedError } from "@/locales/localized-error";
import { tableFieldTerm, tableText, wt } from "@/locales/workspace";
import { optionClasses } from "@/components/table/editor-ui";
import { FieldIcon } from "@/components/table/field-icon";
import { AUTO_LONG_TEXT_SAMPLE_LIMIT, classifyTextFieldDisplay } from "@/components/table/record-page";
import { TableSelect } from "@/components/table/table-select";
import { ConfigInputs, LossyChangeSamples, type Tools } from "./definition";
import type { TableSettingsSaveQueue } from "./table-settings-queue";
import { buildFieldTypeSelectOptions } from "./view-controls";
import { ProblemView } from "./write";

type FieldOption = NonNullable<FieldInfo["config"]["options"]>[number];

type OptionUsageCacheEntry = {
  expiresAt: number;
  counts: Map<string, number>;
};

const OPTION_USAGE_TTL_MS = 15_000;
const optionUsageCache = new Map<string, OptionUsageCacheEntry>();
const autoDisplayHintCache = new Map<string, { expiresAt: number; display: "long" | "short" }>();

export function clearOptionUsageCache() {
  optionUsageCache.clear();
  autoDisplayHintCache.clear();
}

function parseOptionUsageCounts(items: readonly Record<string, unknown>[], fieldID: string): Map<string, number> {
  const counts = new Map<string, number>();
  for (const item of items) {
    const groupObj =
      item.group && typeof item.group === "object"
        ? (item.group as Record<string, unknown>)
        : item;
    const rawKey = groupObj[fieldID];
    const countVal = Number(item.n);
    if (typeof rawKey === "string" && Number.isFinite(countVal)) {
      counts.set(rawKey, countVal);
    }
  }
  return counts;
}

function optionColorIndex(color: string | undefined, option?: FieldOption): number {
  if (color) {
    const idx = colors.indexOf(color as (typeof colors)[number]);
    if (idx >= 0) return idx;
  }
  return resolveOptionColorIndex(option);
}

function stripConfigOptions(raw: FieldInfo["config"] | undefined): Config {
  if (!raw) return {};
  const { options: _opts, ...rest } = raw;
  return {
    ...(rest.display !== undefined ? { display: rest.display } : {}),
    ...(rest.format !== undefined ? { format: rest.format } : {}),
    ...(rest.decimals !== undefined ? { decimals: rest.decimals } : {}),
    ...(rest.currency !== undefined ? { currency: rest.currency } : {}),
    ...(rest.withTime !== undefined ? { withTime: rest.withTime } : {}),
    ...(rest.timezone !== undefined ? { timezone: rest.timezone } : {}),
    ...(rest.multiple !== undefined ? { multiple: rest.multiple } : {}),
    ...(typeof rest.table === "string" ? { table: rest.table } : {}),
  };
}

function normalizeTextDisplayValue(value: unknown): "" | "long" | "short" {
  return value === "long" || value === "short" ? value : "";
}

function mergeConfigProp(
  baseTable: Table,
  fieldID: string,
  prop: "display" | "decimals" | "currency" | "timezone",
  value: Config[typeof prop],
): Config {
  const latestField = baseTable.fields.find((entry) => entry.id === fieldID);
  const merged = stripConfigOptions(latestField?.config);
  if (prop === "display") {
    merged.display = normalizeTextDisplayValue(value) as Config["display"];
  } else if (value === undefined) {
    delete merged[prop];
  } else {
    (merged as Record<string, unknown>)[prop] = value;
  }
  return merged;
}

export type FieldConfigFormProps = {
  table: Table;
  field: FieldInfo;
  view?: View;
  tools: Tools;
  rowsKey: string | number;
  inline?: boolean;
  showPrimaryToggle?: boolean;
  saveQueue?: TableSettingsSaveQueue;
  onShowUndo?: (undoAction: () => void) => void;
  onNavigateToSearchIndex?: () => void;
  onCancel?: () => void;
  onSaved?: () => void;
  onDeleted?: () => void;
  onInlineConfirmChange?: (active: boolean) => void;
  escapeSignal?: number;
};

type ConfigDirtyKey = keyof Config;

const CONFIG_DIRTY_KEYS: readonly ConfigDirtyKey[] = [
  "display",
  "format",
  "decimals",
  "currency",
  "withTime",
  "timezone",
  "multiple",
  "table",
];

type DirtyProps = {
  name: boolean;
  description: boolean;
  kind: boolean;
  configKeys: ReadonlySet<ConfigDirtyKey>;
};

const CLEAN_DIRTY: DirtyProps = {
  name: false,
  description: false,
  kind: false,
  configKeys: new Set<ConfigDirtyKey>(),
};

export function FieldConfigForm({
  table,
  field,
  view,
  tools,
  rowsKey,
  inline = false,
  showPrimaryToggle,
  saveQueue,
  onShowUndo,
  onNavigateToSearchIndex,
  onCancel,
  onSaved,
  onDeleted,
  onInlineConfirmChange,
  escapeSignal = 0,
}: FieldConfigFormProps) {
  const [name, setName] = useState(field.name);
  const [kind, setKind] = useState<Kind>(field.kind as Kind);
  const [description, setDescription] = useState(field.description);
  const [config, setConfig] = useState<Config>(() => stripConfigOptions(field.config));
  const [dirty, setDirty] = useState<DirtyProps>(CLEAN_DIRTY);

  const tableRef = useRef(table);
  tableRef.current = table;
  const dirtyRef = useRef<DirtyProps>(CLEAN_DIRTY);
  dirtyRef.current = dirty;
  const nameRef = useRef(name);
  nameRef.current = name;
  const descriptionRef = useRef(description);
  descriptionRef.current = description;
  const configRef = useRef(config);
  configRef.current = config;

  const [replacement, setReplacement] = useState("");
  const [newOptionName, setNewOptionName] = useState("");
  const [newOptionColor, setNewOptionColor] = useState<string>("blue");
  const [optionNameDrafts, setOptionNameDrafts] = useState<Record<string, string>>({});
  const optionNameDraftsRef = useRef<Record<string, string>>({});
  optionNameDraftsRef.current = optionNameDrafts;
  const [openColorOptionID, setOpenColorOptionID] = useState<string>();
  const [draggingOptionID, setDraggingOptionID] = useState<string>();

  const [mergeSource, setMergeSource] = useState<string>();
  const [mergeTarget, setMergeTarget] = useState<string>("");

  const [deleteOptionTarget, setDeleteOptionTarget] = useState<FieldOption>();
  const [deleteOptionReview, setDeleteOptionReview] = useState<{ impact: Impact; generation: typeof rowsKey }>();
  const [deleteOptionLoading, setDeleteOptionLoading] = useState(false);

  const [deleteFieldOpen, setDeleteFieldOpen] = useState(false);
  const [deleteFieldReplacement, setDeleteFieldReplacement] = useState("");
  const [deleteFieldReview, setDeleteFieldReview] = useState<{ impact: Impact; generation: typeof rowsKey }>();
  const [deleteFieldLoading, setDeleteFieldLoading] = useState(false);

  const [optionUsage, setOptionUsage] = useState<Map<string, number>>();
  const [autoDisplayHint, setAutoDisplayHint] = useState<"long" | "short">();
  const [conflictMessage, setConflictMessage] = useState<string>();
  const [error, setError] = useState<unknown>();
  const [review, setReview] = useState<{ intent: Change; impact: Impact; generation: typeof rowsKey }>();
  const [loading, setLoading] = useState(false);
  const epoch = useRef(0);
  const lastFieldIDRef = useRef(field.id);

  useEffect(() => {
    if (lastFieldIDRef.current !== field.id) {
      lastFieldIDRef.current = field.id;
      setName(field.name);
      setKind(field.kind as Kind);
      setDescription(field.description);
      setConfig(stripConfigOptions(field.config));
      setDirty(CLEAN_DIRTY);
      setOptionNameDrafts({});
      setMergeSource(undefined);
      setDeleteOptionTarget(undefined);
      setDeleteOptionReview(undefined);
      setDeleteFieldOpen(false);
      setDeleteFieldReview(undefined);
      setReview(undefined);
      setConflictMessage(undefined);
      setError(undefined);
      return;
    }
    if (!dirtyRef.current.name) setName(field.name);
    if (!dirtyRef.current.description) setDescription(field.description);
    if (!dirtyRef.current.kind) {
      setKind(field.kind as Kind);
      const serverConfig = stripConfigOptions(field.config);
      setConfig((prev) => {
        if (dirtyRef.current.configKeys.size === 0) {
          return sameCell(prev, serverConfig) ? prev : serverConfig;
        }
        const merged: Config = { ...serverConfig };
        for (const key of dirtyRef.current.configKeys) {
          if (prev[key] === undefined) {
            delete merged[key];
          } else {
            (merged as Record<string, unknown>)[key] = prev[key];
          }
        }
        return sameCell(prev, merged) ? prev : merged;
      });
    }
    setReview(undefined);
    setError(undefined);
  }, [field.id, table.definitionETag, field.name, field.kind, field.description, field.config]);

  useEffect(
    () => () => {
      epoch.current++;
    },
    [],
  );

  const destructive =
    kind !== field.kind ||
    !!config.withTime !== !!field.config.withTime ||
    !!config.multiple !== !!field.config.multiple ||
    config.table !== field.config.table;

  const hasAnyInlineConfirm = Boolean(mergeSource || deleteOptionTarget || deleteFieldOpen || review);

  useEffect(() => {
    onInlineConfirmChange?.(hasAnyInlineConfirm);
  }, [hasAnyInlineConfirm, onInlineConfirmChange]);

  const lastEscapeSignalRef = useRef(escapeSignal);
  useEffect(() => {
    if (escapeSignal === lastEscapeSignalRef.current) return;
    lastEscapeSignalRef.current = escapeSignal;
    if (deleteOptionTarget) {
      setDeleteOptionTarget(undefined);
      setDeleteOptionReview(undefined);
    }
    if (deleteFieldOpen) {
      setDeleteFieldOpen(false);
      setDeleteFieldReview(undefined);
    }
    if (mergeSource) {
      setMergeSource(undefined);
    }
    if (review) {
      setReview(undefined);
    }
  }, [deleteFieldOpen, deleteOptionTarget, escapeSignal, mergeSource, review]);

  const options: FieldOption[] = field.config.options ?? [];
  const canEditOptions = !destructive && optionKind(field.kind) && completeOptions(field);
  const needsAutoDisplayHint = !destructive && kind === "text" && (!config.display || config.display === "auto");

  useEffect(() => {
    if (!needsAutoDisplayHint) {
      setAutoDisplayHint(undefined);
      return;
    }
    const cacheKey = `${table.id}:${field.id}:${table.definitionETag}`;
    const cached = autoDisplayHintCache.get(cacheKey);
    if (cached && cached.expiresAt > Date.now()) {
      setAutoDisplayHint(cached.display);
      return;
    }
    const controller = new AbortController();
    void readRowsWindow(table, undefined, { fields: [field.id], limit: AUTO_LONG_TEXT_SAMPLE_LIMIT }, controller.signal)
      .then((win) => {
        if (controller.signal.aborted) return;
        const values = win.items.map((row) => row.values[field.id]);
        const truncatedCount = win.items.filter((row) => row.truncatedFields?.includes(field.id)).length;
        const probeField: FieldInfo = { ...field, config: { ...field.config, display: "auto" } };
        const detected = classifyTextFieldDisplay(probeField, values, truncatedCount);
        autoDisplayHintCache.set(cacheKey, {
          expiresAt: Date.now() + OPTION_USAGE_TTL_MS,
          display: detected,
        });
        setAutoDisplayHint(detected);
      })
      .catch(() => {
        if (!controller.signal.aborted) setAutoDisplayHint(undefined);
      });
    return () => controller.abort();
  }, [field, needsAutoDisplayHint, table]);

  useEffect(() => {
    if (!canEditOptions || options.length === 0) {
      setOptionUsage(undefined);
      return;
    }
    const cacheKey = `${table.id}:${field.id}:${table.definitionETag}`;
    const cached = optionUsageCache.get(cacheKey);
    if (cached && cached.expiresAt > Date.now()) {
      setOptionUsage(cached.counts);
      return;
    }
    const controller = new AbortController();
    void readStats(
      table,
      {
        aggregate: [{ name: "n", op: "count" }],
        groupBy: [field.id],
        limit: 500,
      },
      controller.signal,
    )
      .then((page) => {
        if (controller.signal.aborted) return;
        const parsed = parseOptionUsageCounts(page.items, field.id);
        optionUsageCache.set(cacheKey, {
          expiresAt: Date.now() + OPTION_USAGE_TTL_MS,
          counts: parsed,
        });
        setOptionUsage(parsed);
      })
      .catch(() => {
        if (!controller.signal.aborted) setOptionUsage(undefined);
      });
    return () => controller.abort();
  }, [canEditOptions, field.id, options.length, table]);

  const fieldTypeOptions = useMemo(() => buildFieldTypeSelectOptions(), []);

  const normalizedName = normalizeSchemaName(name);
  const duplicateName =
    normalizedName !== "" &&
    normalizedName !== field.name &&
    table.fields.some((entry) => entry.id !== field.id && entry.name === normalizedName);

  const needsReplacement = table.primary === field.id && !primaryEligible(kind, config);
  const replacing = needsReplacement ? replacement || undefined : undefined;
  const mixedSettings = destructive && (description !== field.description || normalizedName !== field.name);

  const convertIntent: Change = {
    action: "convertField",
    to: { kind, config },
    replacementPrimary: replacing,
  };

  const displayed = review?.generation === rowsKey ? review : undefined;

  function discardPreview() {
    epoch.current++;
    setReview(undefined);
    setLoading(false);
    setError(undefined);
  }

  function showUndoControl(undoAction: () => void) {
    if (onShowUndo) {
      onShowUndo(undoAction);
      return;
    }
    toast(wt("SettingsSavedUndo"), {
      duration: 4500,
      action: {
        label: wt("SettingsUndo"),
        onClick: undoAction,
      },
    });
  }

  function enqueueInstantFieldPatch<TValue>(params: {
    propKey: string;
    baseline: TValue;
    nextValue: TValue;
    buildPatch: (latestTable?: Table) => FieldPatch;
    buildUndoPatch?: (latestTable?: Table) => FieldPatch;
    readServerValue: (latest: Table) => TValue;
    onSuccess?: () => void;
  }) {
    if (!saveQueue) {
      tools.patchField(field, params.buildPatch(tableRef.current), {
        keepPanel: inline,
        onCommitted: params.onSuccess,
      });
      return;
    }
    setConflictMessage(undefined);
    setError(undefined);
    saveQueue.enqueue<TValue>({
      key: `field:${field.id}:${params.propKey}`,
      baseline: params.baseline,
      readServerValue: params.readServerValue,
      execute: (etag, reqID, latestTable) =>
        unwrapWorkspace<Receipt>(
          client.PATCH("/api/v1/workspace/tables/{id}/fields/{fid}", {
            ...rawResponse,
            params: { path: { id: table.id, fid: field.id } },
            body: { ...params.buildPatch(latestTable), ifDefinitionETag: etag, requestID: reqID },
          }),
        ),
      onCommitted: () => {
        params.onSuccess?.();
        if (params.buildUndoPatch) {
          const buildUndoPatch = params.buildUndoPatch;
          showUndoControl(() => {
            saveQueue.enqueueUndo<TValue>({
              key: `field:${field.id}:${params.propKey}:undo`,
              expectedCurrentValue: params.nextValue,
              readServerValue: params.readServerValue,
              execute: (etag, reqID, latestTable) =>
                unwrapWorkspace<Receipt>(
                  client.PATCH("/api/v1/workspace/tables/{id}/fields/{fid}", {
                    ...rawResponse,
                    params: { path: { id: table.id, fid: field.id } },
                    body: { ...buildUndoPatch(latestTable), ifDefinitionETag: etag, requestID: reqID },
                  }),
                ),
              onConflict: (_latest, message) => setConflictMessage(message || ""),
              onError: (message) => setError(message),
            });
          });
        }
      },
      onConflict: (_latest, message) => setConflictMessage(message || ""),
      onError: (message) => setError(message),
    });
  }

  function commitNameInstant() {
    if (!saveQueue || destructive || duplicateName || !normalizedName || normalizedName === field.name) return;
    const prevName = field.name;
    const submitted = normalizedName;
    enqueueInstantFieldPatch({
      propKey: "name",
      baseline: prevName,
      nextValue: submitted,
      buildPatch: () => ({ name: submitted }),
      buildUndoPatch: () => ({ name: prevName }),
      readServerValue: (latest) => latest.fields.find((f) => f.id === field.id)?.name ?? "",
      onSuccess: () => {
        if (normalizeSchemaName(nameRef.current) === submitted) {
          setDirty((prev) => ({ ...prev, name: false }));
        }
      },
    });
  }

  function commitDescriptionInstant() {
    if (!saveQueue || destructive || description === field.description) return;
    const prevDesc = field.description;
    const submitted = description;
    enqueueInstantFieldPatch({
      propKey: "description",
      baseline: prevDesc,
      nextValue: submitted,
      buildPatch: () => ({ description: submitted }),
      buildUndoPatch: () => ({ description: prevDesc }),
      readServerValue: (latest) => latest.fields.find((f) => f.id === field.id)?.description ?? "",
      onSuccess: () => {
        if (descriptionRef.current === submitted) {
          setDirty((prev) => ({ ...prev, description: false }));
        }
      },
    });
  }

  function commitNumberFormatGrouped(nextConfig: Config) {
    if (!saveQueue || kind !== field.kind) return;
    const prevConfigInput = stripConfigOptions(field.config);
    const nextSnapshot: Config = {
      format: nextConfig.format,
      decimals: nextConfig.decimals,
      currency: nextConfig.currency,
    };
    const prevSnapshot: Config = {
      format: prevConfigInput.format,
      decimals: prevConfigInput.decimals,
      currency: prevConfigInput.currency,
    };
    if (sameCell(prevSnapshot, nextSnapshot)) return;
    enqueueInstantFieldPatch<Config>({
      propKey: "config:numberFormat",
      baseline: prevSnapshot,
      nextValue: nextSnapshot,
      buildPatch: () => ({ config: nextSnapshot }),
      buildUndoPatch: () => ({ config: prevSnapshot }),
      readServerValue: (latest) => {
        const found = latest.fields.find((f) => f.id === field.id);
        if (!found) return {};
        return {
          format: found.config.format,
          decimals: found.config.decimals,
          currency: found.config.currency,
        };
      },
      onSuccess: () => {
        const current = configRef.current;
        setDirty((prev) => {
          const nextKeys = new Set(prev.configKeys);
          if (sameCell(current.format, nextSnapshot.format)) nextKeys.delete("format");
          if (sameCell(current.decimals, nextSnapshot.decimals)) nextKeys.delete("decimals");
          if (sameCell(current.currency, nextSnapshot.currency)) nextKeys.delete("currency");
          return nextKeys.size === prev.configKeys.size ? prev : { ...prev, configKeys: nextKeys };
        });
      },
    });
  }

  function commitConfigDetailInstant(prop: "display" | "decimals" | "currency" | "timezone", nextConfig: Config) {
    if (!saveQueue || destructive) return;
    const prevVal = prop === "display" ? normalizeTextDisplayValue(field.config.display) : field.config[prop];
    const submittedVal = prop === "display" ? normalizeTextDisplayValue(nextConfig.display) : nextConfig[prop];
    if (sameCell(prevVal, submittedVal)) return;
    enqueueInstantFieldPatch({
      propKey: `config:${prop}`,
      baseline: prevVal,
      nextValue: submittedVal,
      buildPatch: (latestTable) => ({
        config: mergeConfigProp(latestTable ?? tableRef.current, field.id, prop, submittedVal),
      }),
      buildUndoPatch: (latestTable) => ({
        config: mergeConfigProp(latestTable ?? tableRef.current, field.id, prop, prevVal),
      }),
      readServerValue: (latest) => {
        const rawVal = latest.fields.find((f) => f.id === field.id)?.config[prop];
        return prop === "display" ? normalizeTextDisplayValue(rawVal) : rawVal;
      },
      onSuccess: () => {
        const currentVal = prop === "display" ? normalizeTextDisplayValue(configRef.current.display) : configRef.current[prop];
        if (sameCell(currentVal, submittedVal)) {
          setDirty((prev) => {
            if (!prev.configKeys.has(prop)) return prev;
            const nextKeys = new Set(prev.configKeys);
            nextKeys.delete(prop);
            return { ...prev, configKeys: nextKeys };
          });
        }
      },
    });
  }

  function handleConfigChange(next: Config) {
    discardPreview();
    const prevConfig = configRef.current;
    const serverRest = stripConfigOptions(field.config);
    setConfig(next);
    setDirty((prev) => {
      const nextKeys = new Set(prev.configKeys);
      for (const key of CONFIG_DIRTY_KEYS) {
        if (!sameCell(next[key], prevConfig[key])) {
          if (sameCell(next[key], serverRest[key])) {
            nextKeys.delete(key);
          } else {
            nextKeys.add(key);
          }
        }
      }
      return { ...prev, configKeys: nextKeys };
    });
  }

  function handleKindChange(nextKind: Kind) {
    discardPreview();
    setKind(nextKind);
    if (nextKind === field.kind) {
      setConfig(stripConfigOptions(field.config));
      setDirty((prev) => ({ ...prev, kind: false, configKeys: new Set<ConfigDirtyKey>() }));
    } else if (nextKind === "number") {
      setConfig({ format: "plain" });
      setDirty((prev) => ({ ...prev, kind: true, configKeys: new Set<ConfigDirtyKey>(["format"]) }));
    } else {
      setConfig({});
      setDirty((prev) => ({ ...prev, kind: true, configKeys: new Set<ConfigDirtyKey>() }));
    }
  }

  function sendConversion(reviewedIntent: Change, impact?: Impact) {
    const flags = impact?.requiresClear ? { force: true, ifTableMatch: impact.tableETag } : undefined;
    tools.send(
      reviewedIntent.action,
      (id) => fieldRequest(table, field.id, reviewedIntent, id, flags),
      () => {
        setDirty(CLEAN_DIRTY);
        setReview(undefined);
        onSaved?.();
      },
      (item) => item.fieldID === field.id && !!item.definitionETag,
      (problem) => {
        try {
          const admitted = admitFieldImpact(table, field, reviewedIntent, problem.impact);
          setReview({ impact: admitted, intent: reviewedIntent, generation: rowsKey });
        } catch (err) {
          setError(err);
        }
      },
      flags?.ifTableMatch ? () => void runPreview(reviewedIntent) : undefined,
      undefined,
      inline,
    );
  }

  async function runPreview(reviewedIntent = convertIntent) {
    const generation = ++epoch.current;
    setReview(undefined);
    setLoading(true);
    setError(undefined);
    try {
      const impact = await previewField(table, field, reviewedIntent);
      if (epoch.current !== generation) return;
      setReview({ impact, intent: reviewedIntent, generation: rowsKey });
    } catch (err) {
      if (epoch.current === generation) setError(err);
    } finally {
      if (epoch.current === generation) setLoading(false);
    }
  }

  function handleSave() {
    if (tools.busy || loading || mixedSettings || duplicateName || !normalizedName) return;
    if (kind === "relation" && !config.table) {
      setError(new LocalizedError(() => wt("TargetTable"), "TargetTable"));
      return;
    }
    if (destructive) {
      if (!displayed) {
        void runPreview();
        return;
      }
      if (displayed.impact.blockers.length) return;
      sendConversion(displayed.intent, displayed.impact);
      return;
    }
    const patch: FieldPatch = {};
    if (normalizedName !== field.name) patch.name = normalizedName;
    if (description !== field.description) patch.description = description;
    if (Object.entries(config).some(([key, value]) => value !== field.config[key as keyof Config])) {
      patch.config = config;
    }
    if (Object.keys(patch).length > 0) {
      tools.patchField(field, patch, {
        keepPanel: inline,
        onCommitted: () => {
          setDirty(CLEAN_DIRTY);
          onSaved?.();
        },
      });
    }
  }

  function runOptionOps(
    ops: OptionOp[],
    queueMeta?: {
      propKey: string;
      baseline: unknown;
      nextValue: unknown;
      undoOps?: OptionOp[];
      readServerValue: (latest: Table) => unknown;
      onSuccess?: () => void;
    },
  ) {
    if (ops.length === 0) return;
    if (saveQueue && queueMeta) {
      enqueueInstantFieldPatch({
        propKey: queueMeta.propKey,
        baseline: queueMeta.baseline,
        nextValue: queueMeta.nextValue,
        buildPatch: () => ({ optionOps: ops }),
        buildUndoPatch: queueMeta.undoOps ? () => ({ optionOps: queueMeta.undoOps }) : undefined,
        readServerValue: queueMeta.readServerValue,
        onSuccess: queueMeta.onSuccess,
      });
      return;
    }
    if (saveQueue) {
      const baselineOptions = field.config.options?.map((opt) => opt.id) ?? [];
      enqueueInstantFieldPatch({
        propKey: `options:${ops[0]?.op ?? "edit"}`,
        baseline: baselineOptions,
        nextValue: baselineOptions,
        buildPatch: () => ({ optionOps: ops }),
        readServerValue: (latest) =>
          latest.fields.find((f) => f.id === field.id)?.config.options?.map((opt) => opt.id) ?? [],
      });
      return;
    }
    if (tools.busy) return;
    tools.patchField(field, { optionOps: ops }, { keepPanel: inline });
  }

  function moveOption(sourceID: string, beforeID: string | null) {
    const prevOrder = options.map((opt) => opt.id);
    const sourceIdx = prevOrder.indexOf(sourceID);
    if (sourceIdx < 0) return;
    const prevBefore = prevOrder[sourceIdx + 1] ?? null;
    const nextOrder = prevOrder.filter((id) => id !== sourceID);
    if (beforeID) {
      const targetIdx = nextOrder.indexOf(beforeID);
      if (targetIdx < 0) return;
      nextOrder.splice(targetIdx, 0, sourceID);
    } else {
      nextOrder.push(sourceID);
    }
    if (sameCell(prevOrder, nextOrder)) return;
    runOptionOps([{ op: "move", id: sourceID, before: beforeID }], {
      propKey: "options:order",
      baseline: prevOrder,
      nextValue: nextOrder,
      undoOps: [{ op: "move", id: sourceID, before: prevBefore }],
      readServerValue: (latest) =>
        latest.fields.find((f) => f.id === field.id)?.config.options?.map((opt) => opt.id) ?? [],
    });
  }

  async function startInlineDeleteOption(option: FieldOption) {
    setMergeSource(undefined);
    setDeleteFieldOpen(false);
    setDeleteOptionTarget(option);
    setDeleteOptionReview(undefined);
    setDeleteOptionLoading(true);
    setError(undefined);
    const generation = ++epoch.current;
    try {
      const impact = await previewField(table, field, {
        action: "removeOption",
        optionOps: [{ op: "remove", id: option.id }],
      });
      if (epoch.current === generation) {
        setDeleteOptionReview({ impact, generation: rowsKey });
      }
    } catch (err) {
      if (epoch.current === generation) setError(err);
    } finally {
      if (epoch.current === generation) setDeleteOptionLoading(false);
    }
  }

  function confirmInlineDeleteOption() {
    if (!deleteOptionTarget) return;
    const intent: Change = {
      action: "removeOption",
      optionOps: [{ op: "remove", id: deleteOptionTarget.id }],
    };
    const impact = deleteOptionReview?.impact;
    const flags = impact?.requiresClear ? { force: true, ifTableMatch: impact.tableETag } : undefined;
    tools.send(
      "removeOption",
      (id) => fieldRequest(table, field.id, intent, id, flags),
      () => {
        setDeleteOptionTarget(undefined);
        setDeleteOptionReview(undefined);
      },
      (item) => item.fieldID === field.id && !!item.definitionETag,
      (problem) => {
        try {
          const admitted = admitFieldImpact(table, field, intent, problem.impact);
          setDeleteOptionReview({ impact: admitted, generation: rowsKey });
        } catch (err) {
          setError(err);
        }
      },
      undefined,
      undefined,
      inline,
    );
  }

  async function startInlineDeleteField(replacementID = deleteFieldReplacement) {
    setMergeSource(undefined);
    setDeleteOptionTarget(undefined);
    setDeleteFieldOpen(true);
    setDeleteFieldReview(undefined);
    setDeleteFieldLoading(true);
    setError(undefined);
    const generation = ++epoch.current;
    try {
      const intent: Change = {
        action: "removeField",
        replacementPrimary: table.primary === field.id ? replacementID || undefined : undefined,
      };
      const impact = await previewField(table, field, intent);
      if (epoch.current === generation) {
        setDeleteFieldReview({ impact, generation: rowsKey });
      }
    } catch (err) {
      if (epoch.current === generation) setError(err);
    } finally {
      if (epoch.current === generation) setDeleteFieldLoading(false);
    }
  }

  function confirmInlineDeleteField() {
    const intent: Change = {
      action: "removeField",
      replacementPrimary: table.primary === field.id ? deleteFieldReplacement || undefined : undefined,
    };
    const impact = deleteFieldReview?.impact;
    const flags = impact?.requiresClear ? { force: true, ifTableMatch: impact.tableETag } : undefined;
    tools.send(
      "removeField",
      (id) => fieldRequest(table, field.id, intent, id, flags),
      () => {
        setDeleteFieldOpen(false);
        setDeleteFieldReview(undefined);
        onDeleted?.();
      },
      (item) => item.fieldID === field.id && !!item.definitionETag,
      (problem) => {
        try {
          const admitted = admitFieldImpact(table, field, intent, problem.impact);
          setDeleteFieldReview({ impact: admitted, generation: rowsKey });
        } catch (err) {
          setError(err);
        }
      },
      undefined,
      undefined,
      inline,
    );
  }

  const lastDeleteRowsKeyRef = useRef(rowsKey);
  useEffect(() => {
    if (lastDeleteRowsKeyRef.current === rowsKey) return;
    lastDeleteRowsKeyRef.current = rowsKey;
    if (deleteFieldOpen) {
      void startInlineDeleteField(deleteFieldReplacement);
    }
  }, [deleteFieldOpen, deleteFieldReplacement, rowsKey]);

  const hasNonDestructiveChanges =
    normalizedName !== field.name ||
    description !== field.description ||
    Object.entries(config).some(([key, value]) => value !== field.config[key as keyof Config]);

  const canSubmit =
    !tools.busy &&
    !loading &&
    !mixedSettings &&
    !duplicateName &&
    !!normalizedName &&
    (destructive || hasNonDestructiveChanges);

  const convertPreview = displayed?.intent.action === "convertField" ? displayed : undefined;
  const loss = convertPreview?.impact.requiresClear ? convertPreview : undefined;
  const losslessPreview = convertPreview && !convertPreview.impact.requiresClear ? convertPreview : undefined;
  const primaryToggleVisible = showPrimaryToggle ?? !inline;

  return (
    <div
      className={inline ? "grid gap-4" : "grid gap-3.5"}
      data-testid={`field-config-form-${field.id}`}
    >
      {conflictMessage !== undefined && (
        <div role="alert" className="rounded-control border border-warning/40 bg-warning-soft px-3 py-2 text-xs text-foreground">
          <p className="font-medium">{wt("SettingsConflictInline")}</p>
          {conflictMessage && <p className="mt-0.5 text-muted-foreground">{conflictMessage}</p>}
        </div>
      )}

      <Field label={tableText("PropertyName")} error={duplicateName ? tableText("DuplicateProperty") : undefined}>
        {({ id, "aria-describedby": describedBy, "aria-invalid": invalid }) => (
          <Input
            id={id}
            aria-label={tableText("PropertyName")}
            aria-describedby={describedBy}
            aria-invalid={invalid}
            value={name}
            disabled={tools.busy}
            onChange={(event) => {
              setName(event.target.value);
              setDirty((prev) => ({ ...prev, name: normalizeSchemaName(event.target.value) !== field.name }));
            }}
            onBlur={commitNameInstant}
            onKeyDown={(event) => {
              if (event.key === "Enter" && !event.nativeEvent.isComposing && saveQueue) {
                event.preventDefault();
                commitNameInstant();
              }
            }}
          />
        )}
      </Field>

      <Field label={tableText("Description")} hint={wt("FieldDescriptionGuide")}>
        {({ id }) => (
          <Textarea
            id={id}
            rows={3}
            aria-label={tableText("Description")}
            placeholder={wt("FieldDescriptionPlaceholder")}
            value={description}
            disabled={tools.busy}
            onChange={(event) => {
              setDescription(event.target.value);
              setDirty((prev) => ({ ...prev, description: event.target.value !== field.description }));
            }}
            onBlur={commitDescriptionInstant}
            onKeyDown={(event) => {
              if ((event.metaKey || event.ctrlKey) && event.key === "Enter" && !event.nativeEvent.isComposing && saveQueue) {
                event.preventDefault();
                commitDescriptionInstant();
              }
            }}
          />
        )}
      </Field>

      <Field label={tableText("FieldType")}>
        {({ id }) => (
          <TableSelect
            id={id}
            aria-label={tableText("FieldType")}
            value={kind}
            disabled={tools.busy}
            searchable
            searchPlaceholder={wt("SearchFieldTypes")}
            options={fieldTypeOptions}
            onChange={(nextValue) => handleKindChange(nextValue as Kind)}
          />
        )}
      </Field>

      {!destructive && primaryEligible(field.kind, field.config) && primaryToggleVisible && (
        <div className="flex items-center justify-between rounded-control border border-border-subtle bg-background px-3 py-2 text-sm">
          <span>{tableText("Primary")}</span>
          <Button
            type="button"
            size="sm"
            variant="outline"
            disabled={tools.busy}
            onClick={() => tools.settings({ primary: table.primary === field.id ? null : field.id }, { keepPanel: inline })}
          >
            {tableText(table.primary === field.id ? "NoPrimary" : "Primary")}
          </Button>
        </div>
      )}

      <div className="grid gap-2">
        <ConfigInputs
          kind={kind}
          config={config}
          set={handleConfigChange}
          currentTablePath={table.path}
          disabled={tools.busy}
          autoDisplayHint={autoDisplayHint}
          onFormatCommit={saveQueue ? commitNumberFormatGrouped : undefined}
          onDisplayCommit={saveQueue ? (nextCfg) => commitConfigDetailInstant("display", nextCfg) : undefined}
          onDetailBlur={saveQueue ? commitConfigDetailInstant : undefined}
        />
      </div>

      {canEditOptions && (
        <div className="grid gap-2.5 rounded-card border border-border-subtle bg-background p-3">
          <div className="flex items-center justify-between gap-2">
            <span className="text-xs font-medium text-muted-foreground">{wt("FieldOptionsHeading")}</span>
            <span className="font-mono text-[11px] tabular-nums text-faint">{options.length}</span>
          </div>
          <div className="grid gap-1">
            {options.map((option, idx) => {
              const colorIdx = optionColorIndex(option.color, option);
              const draftName = optionNameDrafts[option.id] ?? option.name;
              const usageCount = optionUsage?.get(option.id);
              const isMerging = mergeSource === option.id;
              const isDeleting = deleteOptionTarget?.id === option.id;
              return (
                <div
                  key={option.id}
                  data-option-row={option.id}
                  draggable={!tools.busy}
                  onDragStart={(event) => {
                    setDraggingOptionID(option.id);
                    event.dataTransfer.effectAllowed = "move";
                    event.dataTransfer.setData("text/plain", option.id);
                  }}
                  onDragOver={(event) => {
                    if (draggingOptionID && draggingOptionID !== option.id) {
                      event.preventDefault();
                    }
                  }}
                  onDrop={(event) => {
                    event.preventDefault();
                    const source = draggingOptionID || event.dataTransfer.getData("text/plain");
                    setDraggingOptionID(undefined);
                    if (source && source !== option.id) {
                      moveOption(source, option.id);
                    }
                  }}
                  onDragEnd={() => setDraggingOptionID(undefined)}
                  className="grid gap-1.5 rounded-control px-1 py-1 hover:bg-hover/40"
                >
                  <div className="flex items-center gap-1.5">
                    <GripVertical aria-hidden className="size-3.5 shrink-0 cursor-grab text-faint" />
                    <Popover
                      open={openColorOptionID === option.id}
                      onOpenChange={(open) => setOpenColorOptionID(open ? option.id : undefined)}
                    >
                      <PopoverTrigger asChild>
                        <button
                          type="button"
                          aria-label={`${tableText("OptionColors")} ${option.name}`}
                          disabled={tools.busy}
                          className={`inline-flex size-5 shrink-0 items-center justify-center rounded-[5px] ring-1 ring-inset ring-black/10 transition-transform hover:scale-105 ${optionClasses[colorIdx]}`}
                        >
                          <span className="size-1.5 rounded-full bg-current opacity-80" />
                        </button>
                      </PopoverTrigger>
                      <PopoverContent align="start" sideOffset={4} className="w-[188px] p-2">
                        <div className="grid grid-cols-5 gap-1.5" role="group" aria-label={tableText("OptionColors")}>
                          {colors.map((color, swatchIdx) => {
                            const selectedColor = (option.color || "default") === color;
                            return (
                              <button
                                key={color}
                                type="button"
                                aria-label={tableFieldTerm(color)}
                                aria-pressed={selectedColor}
                                title={tableFieldTerm(color)}
                                className={`flex size-7 items-center justify-center rounded-control ring-1 ring-inset ring-black/10 transition-transform hover:scale-105 ${optionClasses[swatchIdx]} ${selectedColor ? "ring-2 ring-primary" : ""}`}
                                onClick={() => {
                                  setOpenColorOptionID(undefined);
                                  if (color === option.color) return;
                                  const prevColor = option.color || "default";
                                  runOptionOps([{ op: "patch", id: option.id, color }], {
                                    propKey: `opt:${option.id}:color`,
                                    baseline: prevColor,
                                    nextValue: color,
                                    undoOps: [{ op: "patch", id: option.id, color: prevColor }],
                                    readServerValue: (latest) =>
                                      latest.fields
                                        .find((f) => f.id === field.id)
                                        ?.config.options?.find((o) => o.id === option.id)?.color ?? "default",
                                  });
                                }}
                              >
                                {selectedColor && <Check className="size-3.5" />}
                              </button>
                            );
                          })}
                        </div>
                      </PopoverContent>
                    </Popover>
                    <Input
                      aria-label={`${wt("Rename")} ${option.name}`}
                      value={draftName}
                      disabled={tools.busy}
                      className="h-7 min-w-0 flex-1 bg-transparent px-2 text-xs shadow-none inset-ring-0 hover:bg-background focus:bg-background focus:inset-ring-1"
                      onChange={(event) =>
                        setOptionNameDrafts((prev) => ({ ...prev, [option.id]: event.target.value }))
                      }
                      onBlur={() => {
                        const clean = normalizeSchemaName(draftName);
                        if (!clean || clean === option.name) {
                          setOptionNameDrafts((prev) => {
                            const next = { ...prev };
                            delete next[option.id];
                            return next;
                          });
                          return;
                        }
                        const prevOptName = option.name;
                        runOptionOps([{ op: "patch", id: option.id, name: clean }], {
                          propKey: `opt:${option.id}:name`,
                          baseline: prevOptName,
                          nextValue: clean,
                          undoOps: [{ op: "patch", id: option.id, name: prevOptName }],
                          readServerValue: (latest) =>
                            latest.fields
                              .find((f) => f.id === field.id)
                              ?.config.options?.find((o) => o.id === option.id)?.name ?? "",
                          onSuccess: () => {
                            if (normalizeSchemaName(optionNameDraftsRef.current[option.id] ?? "") === clean) {
                              setOptionNameDrafts((prev) => {
                                const next = { ...prev };
                                delete next[option.id];
                                return next;
                              });
                            }
                          },
                        });
                      }}
                      onKeyDown={(event) => {
                        if (event.key === "Enter" && !event.nativeEvent.isComposing) {
                          event.preventDefault();
                          event.currentTarget.blur();
                        } else if (event.key === "Escape") {
                          setOptionNameDrafts((prev) => {
                            const next = { ...prev };
                            delete next[option.id];
                            return next;
                          });
                          event.currentTarget.blur();
                        }
                      }}
                    />
                    {usageCount !== undefined && (
                      <span className="shrink-0 font-mono text-[11px] tabular-nums text-muted-foreground">
                        {formatMessage(wt("SettingsOptionUsage"), { count: usageCount })}
                      </span>
                    )}
                    <DropdownMenu>
                      <DropdownMenuTrigger asChild>
                        <Button
                          type="button"
                          size="icon-sm"
                          variant="ghost"
                          data-option-more-trigger={option.id}
                          aria-label={`${tableText("OptionActions")} ${option.name}`}
                          title={tableText("OptionActions")}
                          disabled={tools.busy}
                          className="size-6 shrink-0 text-muted-foreground hover:text-foreground"
                        >
                          <MoreHorizontal className="size-3.5" aria-hidden />
                        </Button>
                      </DropdownMenuTrigger>
                      <DropdownMenuContent align="end" className="w-40 p-1">
                        <DropdownMenuItem
                          disabled={tools.busy || idx === 0}
                          onSelect={() => moveOption(option.id, options[idx - 1].id)}
                        >
                          <ArrowUp className="size-3.5" />
                          {tableText("Up")}
                        </DropdownMenuItem>
                        <DropdownMenuItem
                          disabled={tools.busy || idx === options.length - 1}
                          onSelect={() => moveOption(option.id, options[idx + 2]?.id ?? null)}
                        >
                          <ArrowDown className="size-3.5" />
                          {tableText("Down")}
                        </DropdownMenuItem>
                        {options.length > 1 && (
                          <DropdownMenuItem
                            disabled={tools.busy}
                            onSelect={() => {
                              setDeleteOptionTarget(undefined);
                              setMergeSource(isMerging ? undefined : option.id);
                              const fallback = options.find((o) => o.id !== option.id)?.id ?? "";
                              setMergeTarget(fallback);
                            }}
                          >
                            <Merge className="size-3.5" />
                            {tableText("MergeOptionInto")}
                          </DropdownMenuItem>
                        )}
                        <DropdownMenuSeparator />
                        <DropdownMenuItem
                          destructive
                          disabled={tools.busy}
                          onSelect={() => void startInlineDeleteOption(option)}
                        >
                          <Trash2 className="size-3.5" />
                          {tableText("DeleteOption")}
                        </DropdownMenuItem>
                      </DropdownMenuContent>
                    </DropdownMenu>
                  </div>

                  {isMerging && (
                    <div className="ml-5 grid gap-2 rounded-control border border-warning/40 bg-warning-soft/50 p-2.5 text-xs">
                      <p className="text-foreground">
                        {formatMessage(wt("SettingsMergeConfirm"), {
                          source: option.name,
                          target: options.find((c) => c.id === mergeTarget)?.name ?? "",
                        })}
                      </p>
                      <div className="flex flex-wrap items-center gap-1.5">
                        <div className="min-w-[140px] flex-1">
                          <TableSelect
                            aria-label={tableText("MergeOptionInto")}
                            size="sm"
                            value={mergeTarget}
                            options={options
                              .filter((candidate) => candidate.id !== option.id)
                              .map((candidate) => ({
                                value: candidate.id,
                                label: candidate.name,
                              }))}
                            onChange={(nextValue) => setMergeTarget(nextValue)}
                          />
                        </div>
                        <Button type="button" size="sm" variant="outline" onClick={() => setMergeSource(undefined)}>
                          {tableText("Cancel")}
                        </Button>
                        <Button
                          type="button"
                          size="sm"
                          variant="destructive"
                          disabled={tools.busy || !mergeTarget}
                          onClick={() => {
                            if (!mergeTarget) return;
                            runOptionOps([{ op: "merge", id: option.id, into: mergeTarget }]);
                            setMergeSource(undefined);
                          }}
                        >
                          {wt("SettingsMergeConfirmBtn")}
                        </Button>
                      </div>
                    </div>
                  )}

                  {isDeleting && (
                    <div className="ml-5 grid gap-2 rounded-control border border-destructive/40 bg-destructive/5 p-2.5 text-xs">
                      {deleteOptionLoading ? (
                        <p role="status" className="text-muted-foreground">{tableText("Loading")}</p>
                      ) : (
                        <>
                          <p className="font-medium text-destructive">
                            {formatMessage(tableText("DeleteOptionRows"), {
                              count: deleteOptionReview?.impact.counts.affectedRows ?? 0,
                              name: option.name,
                            })}
                          </p>
                          <div className="flex justify-end gap-1.5">
                            <Button
                              type="button"
                              size="sm"
                              variant="outline"
                              onClick={() => {
                                setDeleteOptionTarget(undefined);
                                setDeleteOptionReview(undefined);
                              }}
                            >
                              {tableText("Cancel")}
                            </Button>
                            <Button
                              type="button"
                              size="sm"
                              variant="destructive"
                              disabled={tools.busy || !!deleteOptionReview?.impact.blockers.length}
                              onClick={confirmInlineDeleteOption}
                            >
                              {tableText("Delete")}
                            </Button>
                          </div>
                        </>
                      )}
                    </div>
                  )}
                </div>
              );
            })}
          </div>

          <div className="flex items-center gap-1.5 pt-1">
            <Input
              aria-label={tableText("AddOption")}
              placeholder={tableText("AddOption")}
              value={newOptionName}
              disabled={tools.busy}
              className="h-7 flex-1 text-xs"
              onChange={(event) => setNewOptionName(event.target.value)}
              onKeyDown={(event) => {
                if (event.key === "Enter" && !event.nativeEvent.isComposing && normalizeSchemaName(newOptionName)) {
                  event.preventDefault();
                  runOptionOps([{ op: "add", name: normalizeSchemaName(newOptionName), color: newOptionColor }]);
                  setNewOptionName("");
                }
              }}
            />
            <div className="w-28 shrink-0">
              <TableSelect
                aria-label={tableText("OptionColors")}
                size="sm"
                value={newOptionColor}
                disabled={tools.busy}
                options={colors.map((color, swatchIdx) => ({
                  value: color,
                  label: tableFieldTerm(color),
                  icon: (
                    <span
                      className={`inline-block size-3 rounded-[3px] ring-1 ring-inset ring-black/10 ${optionClasses[swatchIdx]}`}
                    />
                  ),
                }))}
                onChange={(nextValue) => setNewOptionColor(nextValue)}
              />
            </div>
            <Button
              type="button"
              size="sm"
              variant="outline"
              disabled={tools.busy || !normalizeSchemaName(newOptionName)}
              onClick={() => {
                const clean = normalizeSchemaName(newOptionName);
                if (!clean) return;
                runOptionOps([{ op: "add", name: clean, color: newOptionColor }]);
                setNewOptionName("");
              }}
            >
              <Plus className="size-3.5" />
              {tableText("Add")}
            </Button>
          </div>
        </div>
      )}

      {needsReplacement && (
        <Field label={tableText("Replacement")}>
          {({ id }) => (
            <TableSelect
              id={id}
              aria-label={tableText("Replacement")}
              value={replacement}
              options={[
                { value: "", label: tableText("NoPrimary") },
                ...table.fields
                  .filter((entry) => entry.id !== field.id && primaryEligible(entry.kind, entry.config))
                  .map((entry) => ({
                    value: entry.id,
                    label: entry.name,
                    icon: <FieldIcon kind={entry.kind} className="size-3.5" />,
                  })),
              ]}
              onChange={(nextValue) => {
                discardPreview();
                setReplacement(nextValue);
              }}
            />
          )}
        </Field>
      )}

      {mixedSettings && (
        <p role="alert" className="text-xs text-destructive">
          {wt("SeparateSettings")}
        </p>
      )}

      {loss && (
        <div data-convert-preview="lossy" className="grid gap-1.5 rounded-control border border-destructive/40 bg-destructive/5 p-3 text-xs">
          <p className="font-medium text-destructive">
            {formatMessage(tableText(field.kind === "text" && kind === "number" ? "TextToNumberLoss" : "LossyChange"), {
              count: loss.impact.counts.clearCount,
              rows: loss.impact.counts.rows,
              type: tableFieldTerm(kind),
            })}
          </p>
          <LossyChangeSamples impact={loss.impact} />
          {loss.impact.views.length > 0 && (
            <ul aria-label={tableText("Views")} className="list-disc space-y-0.5 pl-4 text-muted-foreground">
              {loss.impact.views.map((v) => (
                <li key={v.id}>
                  {v.name}
                  {v.effect === "needsRepair" ? ` · ${tableText("RepairView")}` : ""}
                </li>
              ))}
            </ul>
          )}
        </div>
      )}

      {losslessPreview && (
        <div data-convert-preview="lossless" className="grid gap-1.5 rounded-control border border-warning/40 bg-warning-soft/50 p-3 text-xs">
          <p className="font-medium text-foreground">
            {formatMessage(tableText("ChangeFieldType"), {
              name: field.name,
              type: tableFieldTerm(kind),
            })}
          </p>
          <p className="text-muted-foreground">
            {formatMessage(tableText("LossyChange"), {
              count: losslessPreview.impact.counts.clearCount,
              rows: losslessPreview.impact.counts.rows,
              type: tableFieldTerm(kind),
            })}
          </p>
          {losslessPreview.impact.views.length > 0 && (
            <ul aria-label={tableText("Views")} className="list-disc space-y-0.5 pl-4 text-muted-foreground">
              {losslessPreview.impact.views.map((v) => (
                <li key={v.id}>
                  {v.name}
                  {v.effect === "needsRepair" ? ` · ${tableText("RepairView")}` : ""}
                </li>
              ))}
            </ul>
          )}
        </div>
      )}

      {loading && (
        <p role="status" className="text-xs text-muted-foreground">
          {tableText("Loading")}
        </p>
      )}

      {!!error && (
        <div>
          {error instanceof ApiError && error.data ? (
            <ProblemView problem={error.data as Problem} />
          ) : (
            <p role="alert" className="text-xs text-destructive">
              {errorMessage(error)}
            </p>
          )}
        </div>
      )}

      {!!displayed?.impact.blockers.length && (
        <p role="alert" className="text-xs text-destructive">
          {tableText("PropertyChangeBlocked")}
        </p>
      )}

      <ProblemView problem={tools.write.state.problem?.code === "force_required" ? undefined : tools.write.state.problem} />

      {(destructive || !saveQueue) && (
        <div className="flex items-center justify-end gap-2 pt-1">
          {destructive && saveQueue && (
            <Button
              type="button"
              size="sm"
              variant="outline"
              onClick={() => {
                discardPreview();
                setKind(field.kind as Kind);
                setConfig(stripConfigOptions(field.config));
                setDirty((prev) => ({ ...prev, kind: false, configKeys: new Set() }));
              }}
            >
              {tableText("Cancel")}
            </Button>
          )}
          {onCancel && !saveQueue && (
            <Button type="button" size="sm" variant="outline" onClick={onCancel}>
              {tableText("Cancel")}
            </Button>
          )}
          <Button
            type="button"
            size="sm"
            variant={loss ? "destructive" : "default"}
            disabled={!canSubmit || !!displayed?.impact.blockers.length}
            onClick={handleSave}
          >
            {loss
              ? formatMessage(tableText("ClearAndChange"), { n: loss.impact.counts.clearCount })
              : losslessPreview
                ? tableText("Convert")
                : tableText(destructive ? "PreviewImpact" : "Save")}
          </Button>
        </div>
      )}

      {!destructive && ((view && field.id !== table.primary) || field.fullTextEligible) && (
        <div className="grid gap-2 border-t border-border-subtle pt-3 text-xs">
          {view && field.id !== table.primary && (
            <div className="flex items-center justify-between gap-2 py-0.5">
              <span className="text-foreground">{wt("FieldShowInCurrentView")}</span>
              <Switch
                aria-label={wt("FieldShowInCurrentView")}
                checked={!view.view.hidden.includes(field.id)}
                disabled={tools.busy}
                onCheckedChange={(checked) => {
                  const nextHidden =
                    checked === true
                      ? view.view.hidden.filter((id) => id !== field.id)
                      : view.view.hidden.includes(field.id)
                        ? view.view.hidden
                        : [...view.view.hidden, field.id];
                  tools.patchView({ hidden: nextHidden }, view, { keepPanel: true });
                }}
              />
            </div>
          )}
          {field.fullTextEligible && (
            <div className="flex items-center justify-between gap-2 py-0.5">
              <div className="flex min-w-0 items-center gap-1.5">
                <span className="text-foreground">{wt("FieldFullTextReadOnly")}</span>
                <span className="rounded-pill bg-muted px-1.5 py-0.5 text-[10px] font-medium text-muted-foreground">
                  {wt(table.fullText.includes(field.id) ? "FieldFullTextEnabled" : "FieldFullTextDisabled")}
                </span>
              </div>
              <button
                type="button"
                onClick={() => {
                  if (onNavigateToSearchIndex) onNavigateToSearchIndex();
                  else tools.open("TableSettings", "advanced");
                }}
                className="shrink-0 text-xs font-medium text-primary hover:underline"
              >
                {wt("FieldFullTextConfigure")}
              </button>
            </div>
          )}
        </div>
      )}

      {inline && (
        <div className="mt-2 border-t border-border-subtle pt-4">
          {!deleteFieldOpen ? (
            <Button
              type="button"
              size="sm"
              variant="ghost"
              className="text-destructive hover:bg-destructive/10 hover:text-destructive"
              disabled={tools.busy}
              onClick={() => void startInlineDeleteField()}
            >
              <Trash2 className="size-3.5" />
              {tableText("DeleteFieldConfirm")}
            </Button>
          ) : (
            <div className="grid gap-2.5 rounded-card border border-destructive/40 bg-destructive/5 p-3 text-xs">
              <p className="font-semibold text-destructive">
                {formatMessage(tableText("DeleteFieldTitle"), { name: field.name })}
              </p>
              {table.primary === field.id && (
                <Field label={tableText("Replacement")}>
                  {({ id }) => (
                    <TableSelect
                      id={id}
                      aria-label={tableText("Replacement")}
                      size="sm"
                      value={deleteFieldReplacement}
                      options={[
                        { value: "", label: tableText("NoPrimary") },
                        ...table.fields
                          .filter((entry) => entry.id !== field.id && primaryEligible(entry.kind, entry.config))
                          .map((entry) => ({
                            value: entry.id,
                            label: entry.name,
                            icon: <FieldIcon kind={entry.kind} className="size-3.5" />,
                          })),
                      ]}
                      onChange={(nextValue) => {
                        setDeleteFieldReplacement(nextValue);
                        void startInlineDeleteField(nextValue);
                      }}
                    />
                  )}
                </Field>
              )}
              {deleteFieldLoading ? (
                <p role="status" className="text-muted-foreground">{tableText("Loading")}</p>
              ) : (
                <>
                  {deleteFieldReview?.impact && (
                    <p className="text-muted-foreground">
                      {formatMessage(tableText("DeleteFieldEffect"), {
                        count: deleteFieldReview.impact.counts.clearCount,
                      })}
                    </p>
                  )}
                  {deleteFieldReview && deleteFieldReview.impact.views.length > 0 && (
                    <ul aria-label={tableText("Views")} className="list-disc space-y-0.5 pl-4 text-muted-foreground">
                      {[
                        ...new Map(
                          deleteFieldReview.impact.views.map((v) => [
                            v.id,
                            {
                              name: v.name,
                              needsRepair:
                                v.effect === "needsRepair" ||
                                deleteFieldReview.impact.views.some(
                                  (other) => other.id === v.id && other.effect === "needsRepair",
                                ),
                            },
                          ]),
                        ),
                      ].map(([id, info]) => (
                        <li key={id}>
                          {info.name}
                          {info.needsRepair ? ` · ${tableText("RepairView")}` : ""}
                        </li>
                      ))}
                    </ul>
                  )}
                  {!!deleteFieldReview?.impact.blockers.length && (
                    <p role="alert" className="text-destructive">{tableText("PropertyChangeBlocked")}</p>
                  )}
                  <div className="flex justify-end gap-2">
                    <Button
                      type="button"
                      size="sm"
                      variant="outline"
                      onClick={() => {
                        setDeleteFieldOpen(false);
                        setDeleteFieldReview(undefined);
                      }}
                    >
                      {tableText("Cancel")}
                    </Button>
                    <Button
                      type="button"
                      size="sm"
                      variant="destructive"
                      disabled={tools.busy || !deleteFieldReview || !!deleteFieldReview.impact.blockers.length}
                      onClick={confirmInlineDeleteField}
                    >
                      {tableText("DeleteFieldConfirm")}
                    </Button>
                  </div>
                </>
              )}
            </div>
          )}
        </div>
      )}
    </div>
  );
}
