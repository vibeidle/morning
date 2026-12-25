import { automationsText } from "@/locales/automations";
import { useState } from "react";
import { Button } from "@/components/ui/button";
import { Field, Input, NativeSelect, Textarea } from "@/components/ui/form";
import { pointer } from "@/lib/workspace";
import { JSONInput } from "@/components/workspace/tree";

export type InputSchema = {
  type?: unknown;
  properties?: Record<string, InputSchema>;
  required?: string[];
  items?: InputSchema;
  enum?: unknown[];
  description?: string;
  title?: string;
  minimum?: number;
  maximum?: number;
  minItems?: number;
  maxItems?: number;
  minLength?: number;
  maxLength?: number;
  format?: string;
  writeOnly?: boolean;
  [key: string]: unknown;
};
const keywords = new Set([
  "type",
  "properties",
  "required",
  "items",
  "enum",
  "description",
  "title",
  "minimum",
  "maximum",
  "minItems",
  "maxItems",
  "minLength",
  "maxLength",
  "format",
  "writeOnly",
  "additionalProperties",
  "$schema",
  "default",
]);
export function fieldKind(schema: InputSchema): string {
  if (
    !schema ||
    typeof schema !== "object" ||
    Object.keys(schema).some((k) => !keywords.has(k))
  )
    return "json";
  if (schema.enum) return "enum";
  if (schema.type === "object") return schema.properties ? "object" : "json";
  if (schema.type === "array") return schema.items ? "array" : "json";
  return ["string", "boolean", "integer", "number"].includes(
    schema.type as string,
  )
    ? (schema.type as string)
    : "json";
}
function empty(schema: InputSchema): unknown {
  switch (fieldKind(schema)) {
    case "object":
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
export type InputProblem = keyof typeof automationsText;

export function objectInputErrors(schema: InputSchema, text: string): Record<string, InputProblem> {
  let value: unknown;
  try {
    value = JSON.parse(text || "{}");
  } catch {
    return { "": "enterValidJson" };
  }
  if (!value || typeof value !== "object" || Array.isArray(value)) return { "": "enterAnObject" };
  return inputErrors(schema, value);
}

export function inputErrors(
  schema: InputSchema,
  value: unknown,
  path = "",
  required = true,
): Record<string, InputProblem> {
  const errors: Record<string, InputProblem> = {};
  if (value === undefined) return required ? { [path]: "thisFieldIsRequired" } : errors;
  if (!schema || typeof schema !== "object") return errors;
  const kind = fieldKind(schema);
  let message: InputProblem | undefined;
  if (
    kind === "enum" &&
    !schema.enum?.some((v) => JSON.stringify(v) === JSON.stringify(value))
  )
    message = "chooseAValidOption";
  if (kind === "string") {
    if (typeof value !== "string") message = "enterText";
    else if (
      [...value].length < (schema.minLength ?? 0) ||
      [...value].length > (schema.maxLength ?? Infinity)
    )
      message = "checkTheTextLength";
    else if (
      schema.format === "date-time" &&
      (!/^\d{4}-\d\d-\d\dT.*(?:Z|[+-]\d\d:\d\d)$/i.test(value) ||
        Number.isNaN(Date.parse(value)))
    )
      message = "enterADateAndTime";
  }
  if (kind === "integer" || kind === "number") {
    if (
      typeof value !== "number" ||
      !Number.isFinite(value) ||
      (kind === "integer" && !Number.isInteger(value))
    )
      message = kind === "integer" ? "enterAnInteger" : "enterANumber";
    else if (
      value < (schema.minimum ?? -Infinity) ||
      value > (schema.maximum ?? Infinity)
    )
      message = "valueIsOutOfRange";
  }
  if (kind === "boolean" && typeof value !== "boolean")
    message = "chooseYesOrNo";
  if (kind === "object") {
    if (!value || typeof value !== "object" || Array.isArray(value))
      message = "enterAnObject";
    else
      for (const [key, child] of Object.entries(schema.properties!))
        Object.assign(
          errors,
          inputErrors(
            child,
            (value as Record<string, unknown>)[key],
            `${path}${pointer(key)}`,
            schema.required?.includes(key) ?? false,
          ),
        );
  }
  if (kind === "array") {
    if (!Array.isArray(value)) message = "enterAnArray";
    else {
      if (
        value.length < (schema.minItems ?? 0) ||
        value.length > (schema.maxItems ?? Infinity)
      )
        message = "checkTheNumberOfItems";
      value.forEach((v, i) =>
        Object.assign(errors, inputErrors(schema.items!, v, `${path}/${i}`)),
      );
    }
  }
  if (message) errors[path] = message;
  return errors;
}

function JSONField({
  value,
  onChange,
  label,
  onInvalid,
}: {
  value: unknown;
  onChange: (v: unknown) => void;
  label: string;
  onInvalid: (error?: InputProblem) => void;
}) {
  const [text, setText] = useState(() => JSON.stringify(value, null, 2) ?? "");
  return (
    <Textarea
      aria-label={label}
      value={text}
      onChange={(e) => {
        setText(e.target.value);
        try {
          const parsed: unknown = JSON.parse(e.target.value);
          onChange(parsed);
          onInvalid();
        } catch {
          onInvalid("enterValidJson");
        }
      }}
    />
  );
}

function NumberField({
  value,
  onChange,
  onInvalid,
  ...props
}: Omit<
  React.ComponentProps<typeof Input>,
  "value" | "onChange" | "onInvalid"
> & {
  value: string;
  onChange: (v: number) => void;
  onInvalid: (error?: InputProblem) => void;
}) {
  const [text, setText] = useState(value);
  return (
    <Input
      {...props}
      value={text}
      onChange={(e) => {
        setText(e.target.value);
        const number = Number(e.target.value);
        if (e.target.value === "" || !Number.isFinite(number))
          onInvalid("enterANumber");
        else {
          onChange(number);
          onInvalid();
        }
      }}
    />
  );
}

function SchemaField({
  schema,
  value,
  onChange,
  path,
  label,
  required,
  errors,
  invalid,
  blocked,
}: {
  schema: InputSchema;
  value: unknown;
  onChange: (value: unknown) => void;
  path: string;
  label: string;
  required: boolean;
  blocked: boolean;
  errors: Record<string, InputProblem>;
  invalid: (path: string, error?: InputProblem) => void;
}) {
  const kind = fieldKind(schema);
  const [arrayRevision, setArrayRevision] = useState(0);
  const absent = value === undefined;
  const mismatch =
    !absent &&
    ((kind === "object" &&
      (!value || typeof value !== "object" || Array.isArray(value))) ||
      (kind === "array" && !Array.isArray(value)));
  return (
    <div className="grid gap-2" data-input-path={path}>
      <Field
        label={label}
        required={required}
        error={errors[path] && automationsText[errors[path]]}
        hint={schema?.description}
      >
        {(p) => (
          <div className="grid gap-2">
            {!required && absent ? (
              <Button
                type="button"
                variant="outline"
                onClick={() => onChange(empty(schema))}
              >
                {automationsText.settings} {label}
              </Button>
            ) : (
              <>
                {kind === "json" || mismatch ? (
                  <>
                    <p className="text-xs text-muted-foreground">
                      {automationsText.editThisFieldAsJson}
                    </p>
                    <JSONField
                      value={value}
                      label={label}
                      onChange={onChange}
                      onInvalid={(error) => invalid(path, error)}
                    />
                  </>
                ) : kind === "object" ? (
                  <div className="grid gap-3 border-l pl-3">
                    {Object.entries(schema.properties!).map(([key, child]) => (
                      <SchemaField
                        key={key}
                        schema={child}
                        value={
                          (value as Record<string, unknown> | undefined)?.[key]
                        }
                        label={child.title ?? key}
                        path={`${path}${pointer(key)}`}
                        required={schema.required?.includes(key) ?? false}
                        errors={errors}
                        invalid={invalid}
                        blocked={blocked}
                        onChange={(v) => {
                          const next = {
                            ...((value as Record<string, unknown>) ?? {}),
                          };
                          if (v === undefined) delete next[key];
                          else {
                            onChange({ ...next, [key]: v });
                            return;
                          }
                          onChange(next);
                        }}
                      />
                    ))}
                    {Object.entries((value as Record<string, unknown>) ?? {})
                      .filter(([key]) => !schema.properties?.[key])
                      .map(([key, v]) => (
                        <SchemaField
                          key={key}
                          schema={{}}
                          value={v}
                          label={key}
                          path={`${path}${pointer(key)}`}
                          required={false}
                          errors={errors}
                          invalid={invalid}
                          blocked={blocked}
                          onChange={(v) => {
                            const next = {
                              ...(value as Record<string, unknown>),
                            };
                            if (v === undefined) delete next[key];
                            else {
                              onChange({ ...next, [key]: v });
                              return;
                            }
                            onChange(next);
                          }}
                        />
                      ))}
                  </div>
                ) : kind === "array" ? (
                  <div className="grid gap-3">
                    {((value as unknown[]) ?? []).map((v, i) => (
                      <div key={`${arrayRevision}/${i}`} className="grid gap-2">
                        <SchemaField
                          schema={schema.items!}
                          value={v}
                          label={`${label} ${i + 1}`}
                          path={`${path}/${i}`}
                          required
                          errors={errors}
                          invalid={invalid}
                          blocked={blocked}
                          onChange={(next) =>
                            onChange(
                              (value as unknown[]).map((old, j) =>
                                j === i ? next : old,
                              ),
                            )
                          }
                        />
                        <Button
                          type="button"
                          variant="outline"
                          disabled={blocked}
                          onClick={() => {
                            setArrayRevision((v) => v + 1);
                            onChange(
                              (value as unknown[]).filter((_, j) => j !== i),
                            );
                          }}
                        >
                          {automationsText.remove} {label} {i + 1}
                        </Button>
                      </div>
                    ))}
                    <Button
                      type="button"
                      variant="outline"
                      disabled={
                        blocked ||
                        ((value as unknown[]) ?? []).length >=
                          (schema.maxItems ?? Infinity)
                      }
                      onClick={() =>
                        onChange([
                          ...((value as unknown[]) ?? []),
                          empty(schema.items!),
                        ])
                      }
                    >
                      {automationsText.add} {label}
                    </Button>
                  </div>
                ) : kind === "enum" ? (
                  <NativeSelect
                    {...p}
                    value={schema.enum!.findIndex(
                      (v) => JSON.stringify(v) === JSON.stringify(value),
                    )}
                    onChange={(e) =>
                      onChange(schema.enum![Number(e.target.value)])
                    }
                  >
                    <option value={-1}>{automationsText.chooseAnOption}</option>
                    {schema.enum!.map((v, i) => (
                      <option key={i} value={i}>
                        {String(v)}
                      </option>
                    ))}
                  </NativeSelect>
                ) : kind === "boolean" ? (
                  <NativeSelect
                    {...p}
                    value={absent ? "" : String(value)}
                    onChange={(e) =>
                      onChange(
                        e.target.value === ""
                          ? undefined
                          : e.target.value === "true",
                      )
                    }
                  >
                    <option value="">{automationsText.chooseAnOption}</option>
                    <option value="true">{automationsText.yes}</option>
                    <option value="false">{automationsText.no}</option>
                  </NativeSelect>
                ) : kind === "integer" || kind === "number" ? (
                  <NumberField
                    {...p}
                    type="number"
                    min={schema.minimum}
                    max={schema.maximum}
                    step={kind === "integer" ? 1 : "any"}
                    value={String(value ?? "")}
                    onChange={onChange}
                    onInvalid={(error) => invalid(path, error)}
                  />
                ) : (
                  <Input
                    {...p}
                    type={schema.writeOnly === true ? "password" : undefined}
                    autoComplete={schema.writeOnly === true ? "off" : undefined}
                    placeholder={
                      schema.format === "date-time"
                        ? "2030-01-01T09:00:00+08:00"
                        : undefined
                    }
                    value={String(value ?? "")}
                    onChange={(e) => onChange(e.target.value)}
                  />
                )}

                {!required && (
                  <Button
                    type="button"
                    variant="ghost"
                    onClick={() => {
                      invalid(path);
                      onChange(undefined);
                    }}
                  >
                    {automationsText.notSet} {label}
                  </Button>
                )}
              </>
            )}
          </div>
        )}
      </Field>
    </div>
  );
}

export function FunctionInput({
  schema,
  text,
  onChange,
  errors,
  invalid,
}: {
  schema: InputSchema;
  text: string;
  onChange: (text: string) => void;
  errors: Record<string, InputProblem>;
  invalid: (path: string, error?: InputProblem) => void;
}) {
  const [advanced, setAdvanced] = useState(false);
  const [draftProblems, setDraftProblems] = useState<Record<string, InputProblem>>(
    {},
  );
  const reportInvalid = (path: string, error?: InputProblem) => {
    setDraftProblems((prev) => {
      const next = { ...prev };
      for (const key of Object.keys(next))
        if (key === path || key.startsWith(path + "/")) delete next[key];
      if (error) next[path] = error;
      return next;
    });
    invalid(path, error);
  };
  const blocked = Object.keys(draftProblems).length > 0;
  let value: unknown;
  let parsed = true;
  try {
    value = JSON.parse(text || "{}");
  } catch {
    parsed = false;
  }
  const fallback =
    fieldKind(schema) !== "object" ||
    !parsed ||
    !value ||
    typeof value !== "object" ||
    Array.isArray(value);
  return (
    <div className="grid gap-3">
      <Button
        type="button"
        variant="outline"
        disabled={blocked}
        onClick={() => setAdvanced(!advanced)}
      >
        {advanced ? automationsText.formMode : automationsText.advancedJson}
      </Button>
      {advanced || fallback ? (
        <>
          {fallback && <p>{automationsText.editThisInputAsJson}</p>}
          <JSONInput
            label={automationsText.functionInputJsonObject}
            value={text}
            onChange={onChange}
          />
          {Object.entries(errors).map(([path, error]) => (
            <p role="alert" key={path}>
              {path}: {automationsText[error]}
            </p>
          ))}
        </>
      ) : (
        <SchemaField
          key={advanced ? "json" : "form"}
          schema={schema}
          value={value}
          onChange={(v) => onChange(JSON.stringify(v, null, 2))}
          path=""
          label={automationsText.functionInput}
          required
          errors={{ ...errors, ...draftProblems }}
          invalid={reportInvalid}
          blocked={blocked}
        />
      )}
    </div>
  );
}
