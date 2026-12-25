import { useEffect, useRef, useState } from "react";
import { ArrowDown, ArrowUp, Merge, Plus, Trash2 } from "lucide-react";
import { Button } from "@/components/ui/button";
import { Input, NativeSelect } from "@/components/ui/form";
import { ApiError, errorMessage } from "@/lib/api";
import {
  admitFieldImpact,
  colors,
  completeOptions,
  fieldRequest,
  kinds,
  normalizeSchemaName,
  optionKind,
  previewField,
  primaryEligible,
  type Change,
  type Config,
  type FieldPatch,
  type Impact,
  type Kind,
  type OptionOp,
} from "@/lib/workspace-fields";
import type { FieldInfo, Table } from "@/lib/workspace-rows";
import type { Problem } from "@/lib/workspace";
import { formatMessage } from "@/locales/format-message";
import { LocalizedError } from "@/locales/localized-error";
import { tableFieldTerm, tableText, wt } from "@/locales/workspace";
import { ConfigInputs, type Tools } from "./definition";
import { ProblemView } from "./write";

type FieldOption = NonNullable<FieldInfo["config"]["options"]>[number];

export type FieldConfigFormProps = {
  table: Table;
  field: FieldInfo;
  tools: Tools;
  rowsKey: string | number;
  inline?: boolean;
  onCancel?: () => void;
  onSaved?: () => void;
};

export function FieldConfigForm({
  table,
  field,
  tools,
  rowsKey,
  inline = false,
  onCancel,
  onSaved,
}: FieldConfigFormProps) {
  const [name, setName] = useState(field.name);
  const [kind, setKind] = useState<Kind>(field.kind as Kind);
  const [description, setDescription] = useState(field.description);
  const [config, setConfig] = useState<Config>(() => {
    const { options: _options, ...rest } = field.config;
    return rest;
  });
  const [replacement, setReplacement] = useState("");
  const [newOptionName, setNewOptionName] = useState("");
  const [newOptionColor, setNewOptionColor] = useState<string>("default");
  const [mergeSource, setMergeSource] = useState<string>();
  const [mergeTarget, setMergeTarget] = useState<string>("");
  const [error, setError] = useState<unknown>();
  const [review, setReview] = useState<{ intent: Change; impact: Impact; generation: typeof rowsKey }>();
  const [loading, setLoading] = useState(false);
  const epoch = useRef(0);

  useEffect(() => {
    setName(field.name);
    setKind(field.kind as Kind);
    setDescription(field.description);
    const { options: _options, ...rest } = field.config;
    setConfig(rest);
    setReview(undefined);
    setError(undefined);
  }, [field.id, table.definitionETag, field.name, field.kind, field.description, field.config]);

  useEffect(
    () => () => {
      epoch.current++;
    },
    [],
  );

  const normalizedName = normalizeSchemaName(name);
  const duplicateName =
    normalizedName !== "" &&
    normalizedName !== field.name &&
    table.fields.some((entry) => entry.id !== field.id && entry.name === normalizedName);

  const destructive =
    kind !== field.kind ||
    !!config.withTime !== !!field.config.withTime ||
    !!config.multiple !== !!field.config.multiple ||
    config.table !== field.config.table;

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

  function handleConfigChange(next: Config) {
    discardPreview();
    setConfig(next);
  }

  function handleKindChange(nextKind: Kind) {
    discardPreview();
    setKind(nextKind);
    if (nextKind === field.kind) {
      const { options: _options, ...rest } = field.config;
      setConfig(rest);
    } else if (nextKind === "number") {
      setConfig({ format: "plain" });
    } else {
      setConfig({});
    }
  }

  function sendConversion(reviewedIntent: Change, impact?: Impact) {
    const flags = impact?.requiresClear ? { force: true, ifTableMatch: impact.tableETag } : undefined;
    tools.send(
      reviewedIntent.action,
      (id) => fieldRequest(table, field.id, reviewedIntent, id, flags),
      () => onSaved?.(),
      (item) => item.fieldID === field.id && !!item.definitionETag,
      (problem) => {
        try {
          const admitted = admitFieldImpact(table, field, reviewedIntent, problem.impact);
          setReview({ impact: admitted, intent: reviewedIntent, generation: rowsKey });
        } catch (err) {
          setError(err);
        }
      },
      flags?.ifTableMatch ? () => void runPreview(false, reviewedIntent) : undefined,
      undefined,
      inline,
    );
  }

  async function runPreview(applyLossless = false, reviewedIntent = convertIntent) {
    const generation = ++epoch.current;
    setReview(undefined);
    setLoading(true);
    setError(undefined);
    try {
      const impact = await previewField(table, field, reviewedIntent);
      if (epoch.current !== generation) return;
      if (applyLossless && !impact.requiresClear && !impact.blockers.length) {
        sendConversion(reviewedIntent);
      } else {
        setReview({ impact, intent: reviewedIntent, generation: rowsKey });
      }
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
        void runPreview(true);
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
      tools.patchField(field, patch, { keepPanel: inline, onCommitted: onSaved });
    }
  }

  function runOptionOps(ops: OptionOp[]) {
    if (tools.busy || ops.length === 0) return;
    tools.patchField(field, { optionOps: ops }, { keepPanel: inline });
  }

  const hasNonDestructiveChanges =
    normalizedName !== field.name ||
    description !== field.description ||
    Object.entries(config).some(([key, value]) => value !== field.config[key as keyof Config]);

  const canSubmit = !tools.busy && !loading && !mixedSettings && !duplicateName && !!normalizedName && (destructive || hasNonDestructiveChanges);

  const options: FieldOption[] = field.config.options ?? [];
  const canEditOptions = !destructive && optionKind(field.kind) && completeOptions(field);
  const loss = displayed?.intent.action === "convertField" && displayed.impact.requiresClear ? displayed : undefined;

  return (
    <div className={inline ? "grid gap-3 rounded-lg border bg-muted/20 p-3.5" : "grid gap-3"} data-testid={`field-config-form-${field.id}`}>
      <div className="grid gap-3 sm:grid-cols-2">
        <label className="grid gap-1 text-xs font-medium text-muted-foreground">
          {tableText("PropertyName")}
          <Input
            aria-label={tableText("PropertyName")}
            value={name}
            disabled={tools.busy}
            onChange={(event) => setName(event.target.value)}
          />
        </label>
        <label className="grid gap-1 text-xs font-medium text-muted-foreground">
          {tableText("FieldType")}
          <NativeSelect
            aria-label={tableText("FieldType")}
            value={kind}
            disabled={tools.busy}
            onChange={(event) => handleKindChange(event.target.value as Kind)}
          >
            {kinds.map((item) => (
              <option key={item} value={item}>
                {tableFieldTerm(item)}
              </option>
            ))}
          </NativeSelect>
        </label>
      </div>

      {duplicateName && (
        <p role="alert" className="text-xs text-destructive">
          {tableText("DuplicateProperty")}
        </p>
      )}

      <label className="grid gap-1 text-xs font-medium text-muted-foreground">
        {tableText("Description")}
        <Input
          aria-label={tableText("Description")}
          value={description}
          disabled={tools.busy}
          onChange={(event) => setDescription(event.target.value)}
        />
      </label>

      {!destructive && primaryEligible(field.kind, field.config) && (
        <div className="flex items-center justify-between rounded-control border bg-background px-2.5 py-1.5 text-sm">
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
        <ConfigInputs kind={kind} config={config} set={handleConfigChange} currentTablePath={table.path} />
      </div>

      {canEditOptions && (
        <div className="grid gap-2 rounded-control border bg-background p-2.5">
          <div className="text-xs font-medium text-muted-foreground">{tableText("OptionColors")}</div>
          <div className="grid gap-1.5">
            {options.map((option, idx) => (
              <div key={option.id} className="flex flex-wrap items-center gap-1.5">
                <NativeSelect
                  aria-label={`${tableText("OptionColors")} ${option.name}`}
                  value={option.color}
                  disabled={tools.busy}
                  className="h-7 w-24 text-xs"
                  onChange={(event) =>
                    runOptionOps([{ op: "patch", id: option.id, color: event.target.value }])
                  }
                >
                  {colors.map((color) => (
                    <option key={color} value={color}>
                      {tableFieldTerm(color)}
                    </option>
                  ))}
                </NativeSelect>
                <span className="min-w-0 flex-1 truncate text-sm">{option.name}</span>
                <Button
                  type="button"
                  size="icon-sm"
                  variant="ghost"
                  aria-label={`${tableText("Up")} ${option.name}`}
                  disabled={tools.busy || idx === 0}
                  onClick={() => runOptionOps([{ op: "move", id: option.id, before: options[idx - 1].id }])}
                >
                  <ArrowUp className="size-3.5" />
                </Button>
                <Button
                  type="button"
                  size="icon-sm"
                  variant="ghost"
                  aria-label={`${tableText("Down")} ${option.name}`}
                  disabled={tools.busy || idx === options.length - 1}
                  onClick={() =>
                    runOptionOps([{ op: "move", id: option.id, before: options[idx + 2]?.id ?? null }])
                  }
                >
                  <ArrowDown className="size-3.5" />
                </Button>
                {options.length > 1 && (
                  <Button
                    type="button"
                    size="icon-sm"
                    variant="ghost"
                    aria-label={`${tableText("MergeOptionInto")} ${option.name}`}
                    disabled={tools.busy}
                    onClick={() => {
                      setMergeSource(mergeSource === option.id ? undefined : option.id);
                      const fallback = options.find((o) => o.id !== option.id)?.id ?? "";
                      setMergeTarget(fallback);
                    }}
                  >
                    <Merge className="size-3.5" />
                  </Button>
                )}
                <Button
                  type="button"
                  size="icon-sm"
                  variant="ghost"
                  aria-label={`${tableText("DeleteOption")} ${option.name}`}
                  disabled={tools.busy}
                  onClick={() => tools.open("DeleteOption", field.id, undefined, undefined, option)}
                >
                  <Trash2 className="size-3.5 text-destructive" />
                </Button>
                {mergeSource === option.id && (
                  <div className="flex w-full items-center gap-1.5 pt-1">
                    <NativeSelect
                      aria-label={tableText("MergeOptionInto")}
                      value={mergeTarget}
                      onChange={(event) => setMergeTarget(event.target.value)}
                      className="h-7 flex-1 text-xs"
                    >
                      {options
                        .filter((candidate) => candidate.id !== option.id)
                        .map((candidate) => (
                          <option key={candidate.id} value={candidate.id}>
                            {candidate.name}
                          </option>
                        ))}
                    </NativeSelect>
                    <Button
                      type="button"
                      size="sm"
                      variant="outline"
                      disabled={tools.busy || !mergeTarget}
                      onClick={() => {
                        if (!mergeTarget) return;
                        runOptionOps([{ op: "merge", id: option.id, into: mergeTarget }]);
                        setMergeSource(undefined);
                      }}
                    >
                      {tableText("Apply")}
                    </Button>
                  </div>
                )}
              </div>
            ))}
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
                if (event.key === "Enter" && normalizeSchemaName(newOptionName)) {
                  event.preventDefault();
                  runOptionOps([{ op: "add", name: normalizeSchemaName(newOptionName), color: newOptionColor }]);
                  setNewOptionName("");
                }
              }}
            />
            <NativeSelect
              aria-label={tableText("OptionColors")}
              value={newOptionColor}
              disabled={tools.busy}
              className="h-7 w-24 text-xs"
              onChange={(event) => setNewOptionColor(event.target.value)}
            >
              {colors.map((color) => (
                <option key={color} value={color}>
                  {tableFieldTerm(color)}
                </option>
              ))}
            </NativeSelect>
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
        <label className="grid gap-1 text-xs font-medium text-muted-foreground">
          {tableText("Replacement")}
          <NativeSelect
            value={replacement}
            onChange={(event) => {
              discardPreview();
              setReplacement(event.target.value);
            }}
          >
            <option value="">{tableText("NoPrimary")}</option>
            {table.fields
              .filter((entry) => entry.id !== field.id && primaryEligible(entry.kind, entry.config))
              .map((entry) => (
                <option key={entry.id} value={entry.id}>
                  {entry.name}
                </option>
              ))}
          </NativeSelect>
        </label>
      )}

      {mixedSettings && (
        <p role="alert" className="text-xs text-destructive">
          {wt("SeparateSettings")}
        </p>
      )}

      {loss && (
        <div className="rounded-control border border-destructive/40 bg-destructive/5 p-2.5 text-xs">
          <p className="font-medium text-destructive">
            {formatMessage(tableText(field.kind === "text" && kind === "number" ? "TextToNumberLoss" : "LossyChange"), {
              count: loss.impact.counts.clearCount,
              rows: loss.impact.counts.rows,
              type: tableFieldTerm(kind),
            })}
          </p>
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

      <div className="flex items-center justify-end gap-2 pt-1">
        {onCancel && (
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
            : tableText(destructive ? "Convert" : "Save")}
        </Button>
      </div>
    </div>
  );
}
