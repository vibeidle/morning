import { useState } from "react";
import { Button } from "@/components/ui/button";
import { Input, NativeSelect, Textarea } from "@/components/ui/form";
import { object, pointer, pretty, type JSONValue } from "@/lib/workspace";
import { wt } from "@/locales/workspace";
import { numberToken } from "@/lib/workspace-values";

export function JSONInput({
  label,
  value,
  onChange,
  disabled = false,
}: {
  label: string;
  value: string;
  onChange: (text: string) => void;
  disabled?: boolean;
}) {
  return (
    <label className="grid gap-1 text-sm">
      {label}
      <Textarea
        aria-label={label}
        rows={5}
        className="font-mono"
        value={value}
        disabled={disabled}
        onChange={(e) => onChange(e.target.value)}
      />
    </label>
  );
}
export function JSONTree({
  value,
  onChange,
  label = wt("Value"),
  path = "",
  readOnly = false,
  highlightedPath,
}: {
  value: JSONValue;
  onChange: (value: JSONValue) => void;
  label?: string;
  path?: string;
  readOnly?: boolean;
  highlightedPath?: string;
}) {
  const [key, setKey] = useState("");
  const [renaming, setRenaming] = useState<string>();
  const [renameKey, setRenameKey] = useState("");
  const type =
    value === null ? "null" : Array.isArray(value) ? "array" : numberToken(value) ? "number" : typeof value;
  const defaults: Record<string, JSONValue> = {
    string: "",
    number: 0,
    boolean: false,
    null: null,
    object: {},
    array: [],
  };
  const container = type === "object" || type === "array";
  const children = Array.isArray(value)
    ? value.map((item, i) => [String(i), item] as const)
    : Object.entries(object(value));
  const change = (key: string, next?: JSONValue) => {
    if (Array.isArray(value)) {
      const copy = [...value];
      if (next === undefined) copy.splice(Number(key), 1);
      else copy[Number(key)] = next;
      onChange(copy);
    } else {
      const copy = { ...object(value), [key]: next };
      if (next === undefined) delete copy[key];
      onChange(copy);
    }
  };
  return (
    <div
      className={`min-w-0 space-y-1 ${path === highlightedPath ? "rounded-md bg-accent p-2 ring-1 ring-ring" : ""}`}
      data-field-path={path}
      aria-current={path === highlightedPath ? "location" : undefined}
    >
      <div className="flex flex-wrap items-center gap-2 text-sm">
        <span className="break-all font-mono">{label}</span>
        {!readOnly && (
          <NativeSelect
            className="w-28"
            aria-label={`${label} ${wt("Type")}`}
            value={type}
            onChange={(e) => onChange(defaults[e.target.value])}
          >
            {Object.keys(defaults).map((k) => (
              <option key={k}>{k}</option>
            ))}
          </NativeSelect>
        )}
        {!container &&
          (readOnly ? (
            <span className="break-all">{pretty(value)}</span>
          ) : type === "boolean" ? (
            <input
              type="checkbox"
              aria-label={label}
              checked={value === true}
              onChange={(e) => onChange(e.target.checked)}
            />
          ) : type === "null" ? (
            <code>null</code>
          ) : (
            <Input
              className="min-w-28 flex-1"
              aria-label={label}
              type={type === "number" ? "number" : "text"}
              step={type === "number" ? "any" : undefined}
              value={String(value)}
              onChange={(e) => {
                const text = e.target.value;
                if (type === "number") {
                  if (text.trim() && Number.isFinite(e.target.valueAsNumber))
                    onChange(e.target.valueAsNumber);
                } else onChange(text);
              }}
            />
          ))}
      </div>
      {container && (
        <details open>
          <summary className="cursor-pointer text-xs text-muted-foreground">
            {type} · {children.length}
          </summary>
          <div className="space-y-3 border-l pl-3">
            {children.map(([key, child]) => (
              <div className="flex items-start gap-2" key={key}>
                <div className="min-w-0 flex-1">
                  <JSONTree
                    label={key}
                    path={path + pointer(key)}
                    value={child}
                    readOnly={readOnly}
                    highlightedPath={highlightedPath}
                    onChange={(next) => change(key, next)}
                  />
                </div>
                {!readOnly && type === "object" && (
                  <Button
                    size="sm"
                    variant="ghost"
                    aria-label={`${wt("Rename")} ${path + pointer(key)}`}
                    onClick={() => {
                      setRenaming(key);
                      setRenameKey(key);
                    }}
                  >
                    {wt("Rename")}
                  </Button>
                )}
                {!readOnly && (
                  <Button
                    size="sm"
                    variant="ghost"
                    aria-label={`${wt("Remove")} ${path + pointer(key)}`}
                    onClick={() => change(key)}
                  >
                    {wt("Remove")}
                  </Button>
                )}
              </div>
            ))}
            {!readOnly && renaming !== undefined && (
              <div className="space-y-1">
                <div className="flex flex-wrap gap-2">
                  <Input
                    className="w-40"
                    aria-label={`${wt("Rename")} ${label}`}
                    value={renameKey}
                    onChange={(e) => setRenameKey(e.target.value)}
                  />
                  <Button
                    size="sm"
                    variant="outline"
                    disabled={
                      renameKey !== renaming &&
                      Object.hasOwn(object(value), renameKey)
                    }
                    onClick={() => {
                      onChange(
                        Object.fromEntries(
                          Object.entries(object(value)).map(([key, value]) => [
                            key === renaming ? renameKey : key,
                            value,
                          ]),
                        ),
                      );
                      setRenaming(undefined);
                    }}
                  >
                    {wt("Confirm")}
                  </Button>
                  <Button
                    size="sm"
                    variant="ghost"
                    onClick={() => setRenaming(undefined)}
                  >
                    {wt("Cancel")}
                  </Button>
                </div>
                {renameKey !== renaming &&
                  Object.hasOwn(object(value), renameKey) && (
                    <p role="alert">{wt("DuplicateKey")}</p>
                  )}
              </div>
            )}
            {!readOnly && (
              <div className="flex flex-wrap gap-2">
                {type === "object" && (
                  <Input
                    className="w-40"
                    aria-label={`${label} ${wt("Key")}`}
                    value={key}
                    onChange={(e) => setKey(e.target.value)}
                  />
                )}
                <Button
                  size="sm"
                  variant="outline"
                  disabled={
                    type === "object" && Object.hasOwn(object(value), key)
                  }
                  onClick={() => {
                    if (Array.isArray(value)) onChange([...value, ""]);
                    else {
                      change(key, "");
                      setKey("");
                    }
                  }}
                >
                  {wt(type === "array" ? "AddItem" : "AddMember")}
                </Button>
              </div>
            )}
          </div>
        </details>
      )}
    </div>
  );
}
