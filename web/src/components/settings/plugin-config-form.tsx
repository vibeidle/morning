import { Eye, EyeOff, Plus, RotateCcw, Trash2, X } from "lucide-react";
import { useId, useRef, useState } from "react";
import { fieldKind, type InputProblem, type InputSchema } from "@/components/function-input";
import { Button } from "@/components/ui/button";
import { Input, Label, NativeSelect, Switch, Textarea } from "@/components/ui/form";
import { cn } from "@/lib/utils";
import { pointer } from "@/lib/workspace";
import { automationsText } from "@/locales/automations";
import { formatMessage } from "@/locales/format-message";
import { pt } from "@/locales/plugins";

export type ConfigProblem = InputProblem | "ConfigDuplicateKey" | "ConfigEmptyKey";

/** configProblemMessage resolves a validation problem key to localized text during render. */
export function configProblemMessage(problem: ConfigProblem): string {
  if (problem === "ConfigDuplicateKey" || problem === "ConfigEmptyKey") return pt(problem);
  return automationsText[problem];
}

function isStringMapSchema(schema: InputSchema): boolean {
  if (schema.type !== "object" || schema.properties) return false;
  if (schema.additionalProperties === true) return true;
  if (schema.additionalProperties && typeof schema.additionalProperties === "object") {
    return (schema.additionalProperties as InputSchema).type === "string";
  }
  return false;
}

function configFieldKind(schema: InputSchema): string {
  if (isStringMapSchema(schema)) return "string-map";
  return fieldKind(schema);
}

function defaultForSchema(schema: InputSchema): unknown {
  if (schema.default !== undefined) return schema.default;
  switch (configFieldKind(schema)) {
    case "object":
    case "string-map":
      return {};
    case "array":
      return [];
    case "boolean":
      return false;
    case "enum":
      return schema.enum?.[0];
    case "integer":
    case "number":
      return schema.minimum ?? 0;
    case "json":
      return null;
    default:
      return "";
  }
}

function valuesEqual(a: unknown, b: unknown): boolean {
  if (Object.is(a, b)) return true;
  if (typeof a !== typeof b || a === null || b === null) return false;
  if (typeof a === "object") {
    try {
      return JSON.stringify(a) === JSON.stringify(b);
    } catch {
      return false;
    }
  }
  return false;
}

function isTechnicalKey(key: string, schema: InputSchema): boolean {
  if (schema.writeOnly || schema.format === "uri" || schema.format === "url" || schema.format === "hostname") return true;
  return /(?:url|uri|base|endpoint|host|key|token|secret|path|socket|addr|id)$/i.test(key);
}

function formatDefaultPreview(value: unknown): string | undefined {
  if (typeof value === "string" && value !== "") return value;
  if (typeof value === "number" || typeof value === "boolean") return String(value);
  return undefined;
}

type MapRow = { id: number; key: string; value: string };

function mapToRows(value: unknown, nextID: () => number): MapRow[] {
  if (!value || typeof value !== "object" || Array.isArray(value)) return [];
  return Object.entries(value as Record<string, unknown>).map(([k, v]) => ({
    id: nextID(),
    key: k,
    value: typeof v === "string" ? v : v === undefined || v === null ? "" : String(v),
  }));
}

function StringMapEditor({
  value,
  onChange,
  onInvalid,
  disabled,
}: {
  value: unknown;
  onChange: (next: Record<string, string>) => void;
  onInvalid: (problem?: ConfigProblem) => void;
  disabled: boolean;
}) {
  const rowSeq = useRef(0);
  const nextID = () => {
    rowSeq.current += 1;
    return rowSeq.current;
  };
  const [rows, setRows] = useState<MapRow[]>(() => mapToRows(value, nextID));

  const commitRows = (nextRows: MapRow[]) => {
    setRows(nextRows);
    const seen = new Set<string>();
    let duplicate = false;
    let emptyKey = false;
    const result: Record<string, string> = {};
    for (const row of nextRows) {
      const trimmed = row.key.trim();
      if (trimmed === "") {
        if (row.value !== "") emptyKey = true;
        continue;
      }
      if (seen.has(trimmed)) duplicate = true;
      seen.add(trimmed);
      result[trimmed] = row.value;
    }
    if (duplicate) onInvalid("ConfigDuplicateKey");
    else if (emptyKey) onInvalid("ConfigEmptyKey");
    else onInvalid(undefined);
    onChange(result);
  };

  const addRow = () => {
    setRows((prev) => [...prev, { id: nextID(), key: "", value: "" }]);
  };

  const updateRow = (id: number, patch: Partial<Pick<MapRow, "key" | "value">>) => {
    commitRows(rows.map((row) => (row.id === id ? { ...row, ...patch } : row)));
  };

  const removeRow = (id: number) => {
    commitRows(rows.filter((row) => row.id !== id));
  };

  return (
    <div className="grid gap-2">
      {rows.length === 0 ? (
        <div className="flex items-center justify-between gap-2 rounded-control border border-dashed border-border bg-muted/20 px-3 py-2">
          <span className="text-xs text-muted-foreground">{pt("ConfigEmptyMap")}</span>
          <Button type="button" variant="outline" size="sm" disabled={disabled} onClick={addRow}>
            <Plus className="size-3.5" aria-hidden /> {pt("ConfigAddEntry")}
          </Button>
        </div>
      ) : (
        <>
          <div className="grid gap-1.5">
            {rows.map((row) => (
              <div key={row.id} className="grid grid-cols-[minmax(0,1fr)_minmax(0,1.25fr)_auto] items-center gap-1.5">
                <Input
                  value={row.key}
                  disabled={disabled}
                  spellCheck={false}
                  autoCapitalize="none"
                  autoCorrect="off"
                  aria-label={pt("ConfigKeyPlaceholder")}
                  placeholder={pt("ConfigKeyPlaceholder")}
                  className="font-mono text-xs"
                  onChange={(e) => updateRow(row.id, { key: e.target.value })}
                />
                <Input
                  value={row.value}
                  disabled={disabled}
                  spellCheck={false}
                  aria-label={pt("ConfigValuePlaceholder")}
                  placeholder={pt("ConfigValuePlaceholder")}
                  className="font-mono text-xs"
                  onChange={(e) => updateRow(row.id, { value: e.target.value })}
                />
                <Button
                  type="button"
                  variant="ghost"
                  size="icon-sm"
                  disabled={disabled}
                  aria-label={pt("ConfigRemoveEntry")}
                  title={pt("ConfigRemoveEntry")}
                  className="text-muted-foreground hover:text-destructive"
                  onClick={() => removeRow(row.id)}
                >
                  <Trash2 className="size-3.5" aria-hidden />
                </Button>
              </div>
            ))}
          </div>
          <div>
            <Button type="button" variant="outline" size="sm" disabled={disabled} onClick={addRow}>
              <Plus className="size-3.5" aria-hidden /> {pt("ConfigAddEntry")}
            </Button>
          </div>
        </>
      )}
    </div>
  );
}

function SecretStringInput({
  id,
  value,
  initialMasked,
  placeholder,
  describedBy,
  invalid,
  disabled,
  onChange,
}: {
  id: string;
  value: string;
  initialMasked: string;
  placeholder?: string;
  describedBy?: string;
  invalid?: boolean;
  disabled: boolean;
  onChange: (next: string) => void;
}) {
  const [revealed, setRevealed] = useState(false);
  const unchangedMasked = initialMasked !== "" && value === initialMasked;
  return (
    <div className="relative">
      <Input
        id={id}
        type={revealed ? "text" : "password"}
        autoComplete="off"
        spellCheck={false}
        autoCapitalize="none"
        autoCorrect="off"
        disabled={disabled}
        value={value}
        placeholder={unchangedMasked ? pt("ConfigSecretPlaceholder") : placeholder}
        aria-describedby={describedBy}
        aria-invalid={invalid}
        className={cn("font-mono text-xs", value ? "pr-16" : "pr-9")}
        onChange={(e) => onChange(e.target.value)}
      />
      <div className="absolute top-1/2 right-1.5 flex -translate-y-1/2 items-center gap-0.5">
        {value !== "" && (
          <button
            type="button"
            disabled={disabled}
            aria-label={pt("ConfigClearSecret")}
            title={pt("ConfigClearSecret")}
            onClick={() => onChange("")}
            className="rounded p-1 text-muted-foreground transition-colors hover:bg-hover hover:text-foreground disabled:opacity-50"
          >
            <X className="size-3.5" aria-hidden />
          </button>
        )}
        <button
          type="button"
          disabled={disabled}
          aria-label={pt(revealed ? "ConfigHideSecret" : "ConfigShowSecret")}
          title={pt(revealed ? "ConfigHideSecret" : "ConfigShowSecret")}
          aria-pressed={revealed}
          onClick={() => setRevealed((prev) => !prev)}
          className="rounded p-1 text-muted-foreground transition-colors hover:bg-hover hover:text-foreground disabled:opacity-50"
        >
          {revealed ? <EyeOff className="size-3.5" aria-hidden /> : <Eye className="size-3.5" aria-hidden />}
        </button>
      </div>
    </div>
  );
}

function NumberConfigInput({
  id,
  value,
  integer,
  min,
  max,
  placeholder,
  describedBy,
  invalid,
  disabled,
  onChange,
  onInvalid,
}: {
  id: string;
  value: unknown;
  integer: boolean;
  min?: number;
  max?: number;
  placeholder?: string;
  describedBy?: string;
  invalid?: boolean;
  disabled: boolean;
  onChange: (next: number | undefined) => void;
  onInvalid: (problem?: ConfigProblem) => void;
}) {
  const [draft, setDraft] = useState(() => (typeof value === "number" ? String(value) : ""));
  return (
    <Input
      id={id}
      type="number"
      inputMode={integer ? "numeric" : "decimal"}
      min={min}
      max={max}
      step={integer ? 1 : "any"}
      disabled={disabled}
      value={draft}
      placeholder={placeholder}
      aria-describedby={describedBy}
      aria-invalid={invalid}
      onChange={(e) => {
        const raw = e.target.value;
        setDraft(raw);
        if (raw.trim() === "") {
          onInvalid(undefined);
          onChange(undefined);
          return;
        }
        const parsed = Number(raw);
        if (!Number.isFinite(parsed) || (integer && !Number.isInteger(parsed))) {
          onInvalid(integer ? "enterAnInteger" : "enterANumber");
        } else {
          onInvalid(undefined);
          onChange(parsed);
        }
      }}
    />
  );
}

function JsonFallbackInput({
  id,
  value,
  describedBy,
  invalid,
  disabled,
  onChange,
  onInvalid,
}: {
  id: string;
  value: unknown;
  describedBy?: string;
  invalid?: boolean;
  disabled: boolean;
  onChange: (next: unknown) => void;
  onInvalid: (problem?: ConfigProblem) => void;
}) {
  const [draft, setDraft] = useState(() => JSON.stringify(value ?? null, null, 2));
  return (
    <Textarea
      id={id}
      disabled={disabled}
      spellCheck={false}
      value={draft}
      aria-describedby={describedBy}
      aria-invalid={invalid}
      className="min-h-24 font-mono text-xs"
      onChange={(e) => {
        const raw = e.target.value;
        setDraft(raw);
        try {
          onChange(JSON.parse(raw));
          onInvalid(undefined);
        } catch {
          onInvalid("enterValidJson");
        }
      }}
    />
  );
}

function ConfigFieldRow({
  fieldKey,
  schema,
  value,
  defaultValue,
  hasDefault,
  initialValue,
  path,
  required,
  errors,
  onChange,
  onResetField,
  onInvalid,
  disabled,
  resetEpoch,
}: {
  fieldKey: string;
  schema: InputSchema;
  value: unknown;
  defaultValue: unknown;
  hasDefault: boolean;
  initialValue: unknown;
  path: string;
  required: boolean;
  errors: Record<string, ConfigProblem>;
  onChange: (next: unknown) => void;
  onResetField: () => void;
  onInvalid: (path: string, problem?: ConfigProblem) => void;
  disabled: boolean;
  resetEpoch: number;
}) {
  const id = useId();
  const [fieldEpoch, setFieldEpoch] = useState(0);
  const kind = configFieldKind(schema);
  const label = schema.title ?? fieldKey;
  const showMonoKey = Boolean(schema.title && schema.title !== fieldKey);
  const effectiveValue = value === undefined ? defaultValue : value;
  const modified = hasDefault
    ? !valuesEqual(effectiveValue, defaultValue)
    : value !== undefined && !valuesEqual(value, defaultForSchema(schema));
  const initialMasked = schema.writeOnly === true && typeof initialValue === "string" ? initialValue : "";
  const isSecretSaved = schema.writeOnly === true && initialMasked !== "" && effectiveValue === initialMasked;
  const error = errors[path];
  const errorText = error ? configProblemMessage(error) : undefined;
  const hintID = schema.description ? `${id}-hint` : undefined;
  const errorID = errorText ? `${id}-error` : undefined;
  const describedBy = [hintID, errorID].filter(Boolean).join(" ") || undefined;
  const defaultPreview = hasDefault && !schema.writeOnly ? formatDefaultPreview(defaultValue) : undefined;
  const placeholder = defaultPreview ? formatMessage(pt("ConfigDefaultHint"), { value: defaultPreview }) : undefined;

  const handleSingleReset = () => {
    onInvalid(path, undefined);
    setFieldEpoch((prev) => prev + 1);
    onResetField();
  };

  const badges = (
    <>
      {isSecretSaved && (
        <span className="inline-flex items-center rounded-chip bg-success-soft px-1.5 py-0.5 text-[11px] font-medium text-success">
          {pt("ConfigSecretSaved")}
        </span>
      )}
      {modified && (
        <span className="inline-flex items-center rounded-chip bg-primary-soft px-1.5 py-0.5 text-[11px] font-medium text-primary">
          {pt("ConfigModified")}
        </span>
      )}
      {modified && hasDefault && (
        <button
          type="button"
          disabled={disabled}
          aria-label={formatMessage(pt("ConfigResetField"), { field: label })}
          title={formatMessage(pt("ConfigResetField"), { field: label })}
          onClick={handleSingleReset}
          className="inline-flex size-5 items-center justify-center rounded-control text-muted-foreground transition-colors hover:bg-hover hover:text-foreground disabled:opacity-50"
        >
          <RotateCcw className="size-3" aria-hidden />
        </button>
      )}
    </>
  );

  if (kind === "boolean") {
    return (
      <div className="py-3.5 first:pt-0 last:pb-0" data-config-path={path}>
        <div className="flex items-start justify-between gap-4">
          <div className="grid min-w-0 gap-1">
            <div className="flex flex-wrap items-center gap-1.5">
              <Label htmlFor={id} className="cursor-pointer">
                {label}
                {required && <span className="ml-0.5 text-destructive" aria-hidden="true">*</span>}
              </Label>
              {showMonoKey && <code className="font-mono text-[11px] text-faint">{fieldKey}</code>}
              {badges}
            </div>
            {schema.description && (
              <p id={hintID} className="text-xs leading-relaxed text-muted-foreground">{schema.description}</p>
            )}
          </div>
          <Switch
            id={id}
            checked={Boolean(effectiveValue)}
            disabled={disabled}
            aria-describedby={describedBy}
            className="mt-0.5 shrink-0"
            onCheckedChange={(checked) => onChange(checked)}
          />
        </div>
        {errorText && <p id={errorID} role="alert" className="mt-1.5 text-xs text-destructive">{errorText}</p>}
      </div>
    );
  }

  if (kind === "object" && schema.properties) {
    const objValue = (effectiveValue && typeof effectiveValue === "object" && !Array.isArray(effectiveValue)
      ? effectiveValue
      : {}) as Record<string, unknown>;
    const objDefault = (defaultValue && typeof defaultValue === "object" && !Array.isArray(defaultValue)
      ? defaultValue
      : {}) as Record<string, unknown>;
    const objInitial = (initialValue && typeof initialValue === "object" && !Array.isArray(initialValue)
      ? initialValue
      : {}) as Record<string, unknown>;
    return (
      <fieldset className="py-3.5 first:pt-0 last:pb-0" data-config-path={path}>
        <div className="mb-2 grid gap-1">
          <div className="flex flex-wrap items-center gap-1.5">
            <legend className="text-sm font-medium text-foreground">
              {label}
              {required && <span className="ml-0.5 text-destructive" aria-hidden="true">*</span>}
            </legend>
            {showMonoKey && <code className="font-mono text-[11px] text-faint">{fieldKey}</code>}
            {badges}
          </div>
          {schema.description && (
            <p className="text-xs leading-relaxed text-muted-foreground">{schema.description}</p>
          )}
        </div>
        <div className="divide-y divide-border-subtle rounded-card border border-border-subtle bg-muted/20 px-3.5 py-2.5">
          {Object.entries(schema.properties).map(([childKey, childSchema]) => (
            <ConfigFieldRow
              key={childKey}
              fieldKey={childKey}
              schema={childSchema}
              value={objValue[childKey]}
              defaultValue={objDefault[childKey]}
              hasDefault={Object.prototype.hasOwnProperty.call(objDefault, childKey)}
              initialValue={objInitial[childKey]}
              path={`${path}${pointer(childKey)}`}
              required={schema.required?.includes(childKey) ?? false}
              errors={errors}
              disabled={disabled}
              resetEpoch={resetEpoch + fieldEpoch}
              onInvalid={onInvalid}
              onChange={(nextChild) => {
                const next = { ...objValue };
                if (nextChild === undefined) delete next[childKey];
                else next[childKey] = nextChild;
                onChange(next);
              }}
              onResetField={() => {
                const next = { ...objValue };
                if (Object.prototype.hasOwnProperty.call(objDefault, childKey)) {
                  next[childKey] = objDefault[childKey];
                } else {
                  delete next[childKey];
                }
                onChange(next);
              }}
            />
          ))}
        </div>
        {errorText && <p id={errorID} role="alert" className="mt-1.5 text-xs text-destructive">{errorText}</p>}
      </fieldset>
    );
  }

  return (
    <div className="grid gap-1.5 py-3.5 first:pt-0 last:pb-0" data-config-path={path}>
      <div className="flex flex-wrap items-center gap-1.5">
        <Label htmlFor={kind === "string-map" || kind === "array" ? undefined : id}>
          {label}
          {required && <span className="ml-0.5 text-destructive" aria-hidden="true">*</span>}
        </Label>
        {showMonoKey && <code className="font-mono text-[11px] text-faint">{fieldKey}</code>}
        {badges}
      </div>

      {kind === "string-map" ? (
        <StringMapEditor
          key={`${resetEpoch}-${fieldEpoch}`}
          value={effectiveValue}
          disabled={disabled}
          onChange={(next) => onChange(next)}
          onInvalid={(problem) => onInvalid(path, problem)}
        />
      ) : kind === "enum" && schema.enum ? (
        schema.enum.length >= 2 && schema.enum.length <= 4 && schema.enum.every((opt) => String(opt).length <= 18) ? (
          <div role="radiogroup" aria-label={label} className="inline-flex w-fit flex-wrap items-center gap-1 rounded-control bg-muted p-0.5">
            {schema.enum.map((opt, idx) => {
              const selected = JSON.stringify(opt) === JSON.stringify(effectiveValue);
              return (
                <button
                  key={idx}
                  type="button"
                  role="radio"
                  aria-checked={selected}
                  disabled={disabled}
                  onClick={() => onChange(opt)}
                  className={cn(
                    "rounded-[5px] px-2.5 py-1 text-xs font-medium transition-colors",
                    selected ? "bg-card text-foreground shadow-xs" : "text-muted-foreground hover:text-foreground",
                  )}
                >
                  {String(opt)}
                </button>
              );
            })}
          </div>
        ) : (
          <NativeSelect
            id={id}
            disabled={disabled}
            aria-describedby={describedBy}
            aria-invalid={errorText ? true : undefined}
            value={schema.enum.findIndex((opt) => JSON.stringify(opt) === JSON.stringify(effectiveValue))}
            onChange={(e) => {
              const idx = Number(e.target.value);
              onChange(idx >= 0 ? schema.enum![idx] : undefined);
            }}
          >
            <option value={-1}>{automationsText.chooseAnOption}</option>
            {schema.enum.map((opt, idx) => (
              <option key={idx} value={idx}>{String(opt)}</option>
            ))}
          </NativeSelect>
        )
      ) : kind === "integer" || kind === "number" ? (
        <NumberConfigInput
          key={`${resetEpoch}-${fieldEpoch}`}
          id={id}
          value={effectiveValue}
          integer={kind === "integer"}
          min={schema.minimum}
          max={schema.maximum}
          placeholder={placeholder}
          describedBy={describedBy}
          invalid={errorText ? true : undefined}
          disabled={disabled}
          onChange={(next) => onChange(next)}
          onInvalid={(problem) => onInvalid(path, problem)}
        />
      ) : kind === "array" && schema.items ? (
        <div className="grid gap-1.5">
          {(Array.isArray(effectiveValue) ? effectiveValue : []).map((item, idx) => (
            <div key={`${resetEpoch}-${fieldEpoch}-${idx}`} className="flex items-center gap-1.5">
              <Input
                disabled={disabled}
                value={typeof item === "string" || typeof item === "number" ? String(item) : JSON.stringify(item)}
                aria-label={`${label} ${idx + 1}`}
                onChange={(e) => {
                  const arr = Array.isArray(effectiveValue) ? [...effectiveValue] : [];
                  arr[idx] = schema.items?.type === "number" || schema.items?.type === "integer"
                    ? Number(e.target.value)
                    : e.target.value;
                  onChange(arr);
                }}
              />
              <Button
                type="button"
                variant="ghost"
                size="icon-sm"
                disabled={disabled}
                aria-label={formatMessage(pt("ConfigRemoveItem"), { index: idx + 1 })}
                className="text-muted-foreground hover:text-destructive"
                onClick={() => {
                  const arr = Array.isArray(effectiveValue) ? effectiveValue.filter((_, j) => j !== idx) : [];
                  onChange(arr);
                }}
              >
                <Trash2 className="size-3.5" aria-hidden />
              </Button>
            </div>
          ))}
          <div>
            <Button
              type="button"
              variant="outline"
              size="sm"
              disabled={disabled || (Array.isArray(effectiveValue) ? effectiveValue.length : 0) >= (schema.maxItems ?? Infinity)}
              onClick={() => {
                const arr = Array.isArray(effectiveValue) ? effectiveValue : [];
                onChange([...arr, defaultForSchema(schema.items!)]);
              }}
            >
              <Plus className="size-3.5" aria-hidden /> {pt("ConfigAddItem")}
            </Button>
          </div>
        </div>
      ) : kind === "json" ? (
        <JsonFallbackInput
          key={`${resetEpoch}-${fieldEpoch}`}
          id={id}
          value={effectiveValue}
          describedBy={describedBy}
          invalid={errorText ? true : undefined}
          disabled={disabled}
          onChange={onChange}
          onInvalid={(problem) => onInvalid(path, problem)}
        />
      ) : schema.writeOnly === true ? (
        <SecretStringInput
          id={id}
          value={typeof effectiveValue === "string" ? effectiveValue : ""}
          initialMasked={initialMasked}
          placeholder={placeholder}
          describedBy={describedBy}
          invalid={errorText ? true : undefined}
          disabled={disabled}
          onChange={(next) => onChange(next)}
        />
      ) : (
        <Input
          id={id}
          disabled={disabled}
          spellCheck={isTechnicalKey(fieldKey, schema) ? false : undefined}
          autoCapitalize={isTechnicalKey(fieldKey, schema) ? "none" : undefined}
          autoCorrect={isTechnicalKey(fieldKey, schema) ? "off" : undefined}
          placeholder={schema.format === "date-time" ? "2030-01-01T09:00:00+08:00" : placeholder}
          value={typeof effectiveValue === "string" ? effectiveValue : ""}
          aria-describedby={describedBy}
          aria-invalid={errorText ? true : undefined}
          className={isTechnicalKey(fieldKey, schema) ? "font-mono text-xs" : undefined}
          onChange={(e) => onChange(e.target.value)}
        />
      )}

      {schema.description && !errorText && (
        <p id={hintID} className="text-xs leading-relaxed text-muted-foreground">{schema.description}</p>
      )}
      {errorText && (
        <p id={errorID} role="alert" className="text-xs text-destructive">{errorText}</p>
      )}
    </div>
  );
}

/**
 * PluginConfigForm renders plugin configSchema as calm, setting-oriented controls
 * (switches for booleans, key-value editors for string maps, revealable password
 * inputs for writeOnly secrets, and per-field modified indicators) without exposing
 * automation function-call chrome.
 */
export function PluginConfigForm({
  schema,
  value,
  defaults,
  initialConfig,
  errors,
  disabled,
  resetEpoch,
  onChange,
  onInvalid,
}: {
  schema: InputSchema;
  value: Record<string, unknown>;
  defaults: Record<string, unknown>;
  initialConfig: Record<string, unknown>;
  errors: Record<string, ConfigProblem>;
  disabled: boolean;
  resetEpoch: number;
  onChange: (next: Record<string, unknown>) => void;
  onInvalid: (path: string, problem?: ConfigProblem) => void;
}) {
  const properties = schema.properties ?? {};
  const propertyEntries = Object.entries(properties);
  const extraKeys = Object.keys(value).filter((key) => !Object.prototype.hasOwnProperty.call(properties, key));

  if (propertyEntries.length === 0 && extraKeys.length === 0) {
    return <p className="py-4 text-sm text-muted-foreground">{pt("ConfigNoFields")}</p>;
  }

  return (
    <div className="divide-y divide-border-subtle">
      {propertyEntries.map(([key, childSchema]) => (
        <ConfigFieldRow
          key={key}
          fieldKey={key}
          schema={childSchema}
          value={value[key]}
          defaultValue={defaults[key]}
          hasDefault={Object.prototype.hasOwnProperty.call(defaults, key)}
          initialValue={initialConfig[key]}
          path={pointer(key)}
          required={schema.required?.includes(key) ?? false}
          errors={errors}
          disabled={disabled}
          resetEpoch={resetEpoch}
          onInvalid={onInvalid}
          onChange={(nextVal) => {
            const next = { ...value };
            if (nextVal === undefined) delete next[key];
            else next[key] = nextVal;
            onChange(next);
          }}
          onResetField={() => {
            const next = { ...value };
            if (Object.prototype.hasOwnProperty.call(defaults, key)) {
              next[key] = defaults[key];
            } else {
              delete next[key];
            }
            onChange(next);
          }}
        />
      ))}
      {extraKeys.map((key) => (
        <ConfigFieldRow
          key={key}
          fieldKey={key}
          schema={{}}
          value={value[key]}
          defaultValue={defaults[key]}
          hasDefault={Object.prototype.hasOwnProperty.call(defaults, key)}
          initialValue={initialConfig[key]}
          path={pointer(key)}
          required={false}
          errors={errors}
          disabled={disabled}
          resetEpoch={resetEpoch}
          onInvalid={onInvalid}
          onChange={(nextVal) => {
            const next = { ...value };
            if (nextVal === undefined) delete next[key];
            else next[key] = nextVal;
            onChange(next);
          }}
          onResetField={() => {
            const next = { ...value };
            delete next[key];
            onChange(next);
          }}
        />
      ))}
    </div>
  );
}
