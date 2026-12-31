import { useEffect, useMemo, useRef, useState } from "react";
import {
  ArrowDown,
  ArrowUp,
  ArrowUpDown,
  Check,
  ChevronDown,
  Columns3,
  GripVertical,
  ListFilter,
  MoreHorizontal,
  Plus,
  Search,
  Settings2,
  Trash2,
  X,
} from "lucide-react";
import { Popover as PopoverPrimitive } from "radix-ui";
import { Button } from "@/components/ui/button";
import { Input, Switch, Textarea } from "@/components/ui/form";
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuRadioGroup, DropdownMenuRadioItem, DropdownMenuTrigger, Popover, PopoverContent, PopoverTrigger } from "@/components/ui/menu";
import { type Schemas } from "@/lib/api";
import { colors, moveBefore, normalizeSchemaName, optionKind, type Kind } from "@/lib/workspace-fields";
import { resolveWorkspaceRefs, useWorkspaceRefs, type WorkspaceRefs } from "@/lib/workspace-refs";
import { parseInput, sameCell, type FieldInfo, type Table, type View } from "@/lib/workspace-rows";
import { cellText } from "@/lib/workspace-values";
import { formatMessage } from "@/locales/format-message";
import { fieldTerm, shellText as viewText, tableFieldTerm, wt, workspaceLocale } from "@/locales/workspace";
import { ToolDialog, type Tools } from "./definition";
import { TablePickerCombobox } from "./table-picker-combobox";
import { ProblemView } from "./write";
import { OptionList } from "@/components/table/option-list";
import { OptionChip, optionClasses } from "@/components/table/editor-ui";
import { IdentityPicker, PageLinkPicker, RelationPicker } from "@/components/table/references";
import { FieldIcon } from "@/components/table/field-icon";
import { TableSelect, type TableSelectOption } from "@/components/table/table-select";
import type { ViewPresentationPatch } from "@/components/table/view-session";

type Filter = Schemas["http.TableFilterInput"];
const comparisonSigns: Record<string, string> = { eq: "=", isNot: "≠", lt: "<", lte: "≤", gt: ">", gte: "≥" };

export const FIELD_TYPE_GROUPS: ReadonlyArray<{
  labelKey: "FieldGroupBasic" | "FieldGroupFilesRelations" | "FieldGroupNativeRefs" | "FieldGroupSystem";
  kinds: readonly Kind[];
}> = [
  { labelKey: "FieldGroupBasic", kinds: ["text", "number", "select", "multiSelect", "date", "checkbox", "url"] },
  { labelKey: "FieldGroupFilesRelations", kinds: ["attachment", "file", "relation"] },
  { labelKey: "FieldGroupNativeRefs", kinds: ["identity", "message", "session"] },
  { labelKey: "FieldGroupSystem", kinds: ["createdAt", "updatedAt", "createdBy", "updatedBy"] },
];

export function buildFieldTypeSelectOptions(): TableSelectOption[] {
  const out: TableSelectOption[] = [];
  for (const group of FIELD_TYPE_GROUPS) {
    const groupLabel = wt(group.labelKey);
    for (const kind of group.kinds) {
      out.push({
        value: kind,
        label: tableFieldTerm(kind),
        group: groupLabel,
        icon: <FieldIcon kind={kind} className="size-3.5" />,
      });
    }
  }
  return out;
}

function resolveRefLabel(field: FieldInfo, id: string, refs?: WorkspaceRefs): string {
  if (!refs) return id;
  if (field.kind === "relation") {
    if (refs.rows?.[id]?.title) return refs.rows[id].title;
    const tableID = field.config.table;
    if (tableID && refs.rows?.[`${tableID}:${id}`]?.title) return refs.rows[`${tableID}:${id}`].title;
    return id;
  }
  if (field.kind === "identity") {
    const entry = refs.identities?.[id];
    if (entry?.name) return entry.name;
    return id;
  }
  if (field.kind === "file") {
    const entry = refs.files?.[id];
    if (entry?.path) return entry.path.split("/").at(-1) || entry.path;
    return id;
  }
  return id;
}

function collectUnresolvedRefURIs(
  drafts: readonly Draft[],
  table: Table,
  refs: WorkspaceRefs | undefined,
  resolvedLabels: Record<string, string>,
): Array<{ id: string; uri: string; kind: "relation" | "identity" | "file" }> {
  const out: Array<{ id: string; uri: string; kind: "relation" | "identity" | "file" }> = [];
  const seen = new Set<string>();
  const visit = (node: Draft) => {
    if (node.args) {
      for (const child of node.args) visit(child);
      return;
    }
    const field = table.fields.find((f) => f.id === node.field);
    if (!field || !["relation", "identity", "file"].includes(field.kind)) return;
    const values = [node.value, ...(node.values ?? [])];
    for (const raw of values) {
      if (typeof raw !== "string" || !raw || seen.has(raw) || resolvedLabels[raw]) continue;
      if (resolveRefLabel(field, raw, refs) !== raw) continue;
      seen.add(raw);
      if (field.kind === "relation" && field.config.table) {
        out.push({
          id: raw,
          kind: "relation",
          uri: `morning://tables/${encodeURIComponent(field.config.table)}/rows/${encodeURIComponent(raw)}`,
        });
      } else if (field.kind === "file") {
        out.push({
          id: raw,
          kind: "file",
          uri: `morning://files/${encodeURIComponent(raw)}`,
        });
      } else if (field.kind === "identity" && raw.startsWith("morning://")) {
        out.push({ id: raw, kind: "identity", uri: raw });
      }
    }
  };
  for (const draft of drafts) visit(draft);
  return out;
}

function displayValue(field: FieldInfo | undefined, value: unknown, refs?: WorkspaceRefs): string {
  if (value == null) return "";
  if (field && optionKind(field.kind)) return field.config.options?.find(option => option.id === value)?.name ?? String(value);
  if (field && typeof value === "string" && ["relation", "identity", "file"].includes(field.kind)) {
    return resolveRefLabel(field, value, refs);
  }
  if (typeof value === "number") return new Intl.NumberFormat(workspaceLocale()).format(value);
  if (typeof value === "boolean") return viewText(value ? "true" : "false");
  return cellText(value);
}

function condition(table: Table, filter: Filter, refs?: WorkspaceRefs): string {
  if ("all" in filter) return viewText("AllRows");
  if ("args" in filter) return `${fieldTerm(filter.op)} (${filter.args.map(item => condition(table, item, refs)).join(", ")})`;
  const field = table.fields.find(entry => entry.id === filter.field);
  const value = (operand: unknown) => displayValue(field, operand, refs);
  const property = field?.name ?? viewText("MissingField");
  const label = comparisonSigns[filter.op] ?? fieldTerm(filter.op).toLocaleLowerCase();
  if (filter.op === "is") return `${property}: ${value("value" in filter ? filter.value : undefined)}`;
  if (presence.includes(filter.op)) return `${property}: ${label}`;
  const parts = [property + ":", label];
  if ("values" in filter) parts.push(filter.values.map(value).join(", "));
  else if ("start" in filter) parts.push(`${value(filter.start)} – ${value(filter.end)}`);
  else if ("value" in filter) parts.push(value(filter.value));
  return parts.join(" ");
}

export function filterChips(table: Table, filter?: Filter, refs?: WorkspaceRefs) {
  const entries: { key: string; path: number[]; label: string }[] = [];
  function visit(current: Filter, path: number[] = []) {
    if ("args" in current) {
      if (current.op === "not" || current.op === "and" || current.op === "or") entries.push({ key: `group-${path.join(".")}`, path, label: condition(table, current, refs) });
      if (current.op !== "not") current.args.forEach((child, index) => visit(child, [...path, index]));
    }
    else entries.push({ key: path.join("."), path, label: condition(table, current, refs) });
  }
  if (filter) visit(filter);
  return entries;
}

export function countFilterLeaves(filter?: Filter): number {
  if (!filter) return 0;
  if ("all" in filter) return 0;
  if ("args" in filter) return filter.args.reduce((sum, child) => sum + countFilterLeaves(child), 0);
  return 1;
}

export type Draft = {
  all?: boolean;
  op?: string;
  args?: Draft[];
  field?: string;
  value?: unknown;
  values?: unknown[];
  start?: unknown;
  end?: unknown;
};

const presence = ["exists", "isMissing", "isNull", "isEmpty", "isNotEmpty"],
  lists = ["in", "hasAny", "hasAll"];

class OperandText {
  constructor(readonly text: string) {}
}

function validFilter(draft: Draft, table: Table): boolean {
  if (draft.all) return true;
  if (draft.args)
    return (
      !!draft.args.length &&
      (draft.op !== "not" || draft.args.length === 1) &&
      draft.args.every((entry) => validFilter(entry, table))
    );
  const field = table.fields.find((item) => item.id === draft.field),
    op = draft.op ?? "";
  if (!field || !field.operators.includes(op) || (op === "text.search" && !field.fullTextSelected))
    return false;
  const valid = (value: unknown) =>
    value != null &&
    (!optionKind(field.kind) ||
      op === "text.search" ||
      !!field.config.options?.some((entry) => entry.id === value));
  return (
    presence.includes(op) ||
    (lists.includes(op)
      ? !!draft.values?.length && draft.values.every(valid)
      : op === "range"
        ? valid(draft.start) && valid(draft.end)
        : valid(draft.value))
  );
}

function ChoiceMenu({
  label,
  value,
  choices,
  change,
  className,
  compact = false,
  icon,
}: {
  label: string;
  value: string;
  choices: { value: string; label: string; icon?: React.ReactNode }[];
  change: (value: string) => void;
  className?: string;
  compact?: boolean;
  icon?: React.ReactNode;
}) {
  const selected = choices.find(choice => choice.value === value);
  return <DropdownMenu modal={false}>
    <DropdownMenuTrigger asChild>
      <Button
        type="button"
        variant={compact ? "ghost" : "outline"}
        className={`h-7 justify-between gap-1 text-xs ${compact ? "px-1.5" : "px-2"} ${className ?? ""}`}
        aria-label={label}
      >
        <span className="flex min-w-0 items-center gap-1.5 truncate">
          {selected?.icon ?? icon}
          <span className="truncate">{selected?.label || label}</span>
        </span>
        <ChevronDown className="size-3 shrink-0 text-muted-foreground" aria-hidden />
      </Button>
    </DropdownMenuTrigger>
    <DropdownMenuContent aria-label={label} className="max-h-64 overflow-y-auto">
      <DropdownMenuRadioGroup value={value} onValueChange={change}>
        {choices.map(choice => (
          <DropdownMenuRadioItem key={choice.value} value={choice.value} className="gap-1.5 text-xs">
            {choice.icon}
            <span>{choice.label}</span>
          </DropdownMenuRadioItem>
        ))}
      </DropdownMenuRadioGroup>
    </DropdownMenuContent>
  </DropdownMenu>;
}

function OptionValue({ field, value, change, label }: { field: FieldInfo; value: unknown; change: (value: unknown) => void; label: string }) {
  const [open, setOpen] = useState(false);
  const [query, setQuery] = useState("");
  const input = useRef<HTMLInputElement>(null);
  const selected = typeof value === "string" ? [value] : [];
  return <Popover open={open} onOpenChange={value => { setOpen(value); if (!value) setQuery(""); }}>
    <PopoverTrigger asChild><Button type="button" variant="outline" aria-label={label} className="h-7 min-w-28 justify-start px-2 text-xs">
      {selected.length ? <OptionChip field={field} id={selected[0]} /> : <span className="text-muted-foreground">{viewText("ChooseValue")}</span>}
    </Button></PopoverTrigger>
    <PopoverContent aria-label={label} onOpenAutoFocus={event => { event.preventDefault(); input.current?.focus({ preventScroll: true }); }}>
      <OptionList field={field} selected={selected} query={query} search={setQuery} inputRef={input} choose={id => { change(id); setOpen(false); }} />
    </PopoverContent>
  </Popover>;
}

function InlineOptionValue({ field, selected, change, multiple }: { field: FieldInfo; selected: string[]; change: (value: string) => void; multiple?: boolean }) {
  const [query, setQuery] = useState("");
  return <OptionList field={field} selected={selected} query={query} search={setQuery} choose={change} multiple={multiple} leadingCheck />;
}

function Operand({
  field,
  op,
  value,
  change,
  label,
  inline = false,
  refs,
  resolvedLabels,
  onResolveLabel,
}: {
  field: FieldInfo;
  op: string;
  value: unknown;
  change: (value: unknown) => void;
  label: string;
  inline?: boolean;
  refs?: WorkspaceRefs;
  resolvedLabels?: Record<string, string>;
  onResolveLabel?: (id: string, title: string) => void;
}) {
  if (optionKind(field.kind) && op !== "text.search") return inline ? <InlineOptionValue field={field} selected={typeof value === "string" ? [value] : []} change={change} /> : <OptionValue field={field} value={value} change={change} label={label} />;
  if (field.kind === "relation") return <RelationOperand field={field} value={value} change={change} label={label} inline={inline} refs={refs} resolvedLabels={resolvedLabels} onResolveLabel={onResolveLabel} />;
  if (field.kind === "identity") return <IdentityOperand field={field} value={value} change={change} label={label} inline={inline} refs={refs} resolvedLabels={resolvedLabels} onResolveLabel={onResolveLabel} />;
  if (field.kind === "file" && inline) return <PageLinkPicker selected={typeof value === "string" ? value : undefined} choose={caption => { onResolveLabel?.(caption.id, caption.name); change(caption.id); }} />;
  if (field.kind === "file") {
    const fileLabel = typeof value === "string" ? (resolvedLabels?.[value] ?? resolveRefLabel(field, value, refs)) : viewText("ChooseValue");
    return <Popover>
      <PopoverTrigger asChild><Button type="button" variant="outline" aria-label={label} className="h-7 max-w-44 justify-start truncate px-2 text-xs">{fileLabel}</Button></PopoverTrigger>
      <PopoverContent aria-label={label}><PageLinkPicker selected={typeof value === "string" ? value : undefined} choose={caption => { onResolveLabel?.(caption.id, caption.name); change(caption.id); }} /></PopoverContent>
    </Popover>;
  }
  if (field.kind === "checkbox") return <div className="flex h-7 items-center gap-2 rounded-control border px-2 text-xs">
    <Switch aria-label={label} checked={value === true} onCheckedChange={checked => change(checked === true)} />
    <span>{viewText(value === true ? "true" : "false")}</span>
  </div>;
  return (
    <Input
      type={field.kind === "number" ? "number" : field.kind === "date" ? field.config.withTime ? "datetime-local" : "date" : "text"}
      step={field.kind === "number" ? "any" : undefined}
      aria-label={label}
      className="h-7 min-w-28 text-xs"
      value={value instanceof OperandText ? value.text : cellText(value)}
      onChange={(event) => change(new OperandText(event.target.value))}
    />
  );
}

function RelationOperand({
  field,
  value,
  change,
  label,
  inline,
  refs,
  resolvedLabels,
  onResolveLabel,
}: {
  field: FieldInfo;
  value: unknown;
  change: (value: unknown) => void;
  label: string;
  inline: boolean;
  refs?: WorkspaceRefs;
  resolvedLabels?: Record<string, string>;
  onResolveLabel?: (id: string, title: string) => void;
}) {
  const inputRef = useRef<HTMLInputElement>(null), [query, search] = useState("");
  const [open, setOpen] = useState(false);
  const picker = <RelationPicker field={field} query={query} selected={typeof value === "string" ? [value] : []} inputRef={inputRef}
    search={search} choose={caption => { onResolveLabel?.(caption.id, caption.name); change(caption.id); setOpen(false); }} removeLast={() => change(undefined)} commit={() => setOpen(false)} />;
  if (inline) return picker;
  const shown = typeof value === "string" ? (resolvedLabels?.[value] ?? resolveRefLabel(field, value, refs)) : viewText("ChooseValue");
  return <Popover open={open} onOpenChange={setOpen}>
    <PopoverTrigger asChild><Button type="button" variant="outline" aria-label={label} className="h-7 max-w-44 justify-start truncate px-2 text-xs">{shown}</Button></PopoverTrigger>
    <PopoverContent aria-label={label}>{picker}</PopoverContent>
  </Popover>;
}

function IdentityOperand({
  field,
  value,
  change,
  label,
  inline,
  refs,
  resolvedLabels,
  onResolveLabel,
}: {
  field: FieldInfo;
  value: unknown;
  change: (value: unknown) => void;
  label: string;
  inline: boolean;
  refs?: WorkspaceRefs;
  resolvedLabels?: Record<string, string>;
  onResolveLabel?: (id: string, title: string) => void;
}) {
  const inputRef = useRef<HTMLInputElement>(null), [query, search] = useState("");
  const [open, setOpen] = useState(false);
  const picker = <IdentityPicker field={field} query={query} selected={typeof value === "string" ? [value] : []} inputRef={inputRef}
    search={search} choose={caption => { onResolveLabel?.(caption.id, caption.name); change(caption.id); setOpen(false); }} removeLast={() => change(undefined)} commit={() => setOpen(false)} />;
  if (inline) return picker;
  const shown = typeof value === "string" ? (resolvedLabels?.[value] ?? resolveRefLabel(field, value, refs)) : viewText("ChooseValue");
  return <Popover open={open} onOpenChange={setOpen}>
    <PopoverTrigger asChild><Button type="button" variant="outline" aria-label={label} className="h-7 max-w-44 justify-start truncate px-2 text-xs">{shown}</Button></PopoverTrigger>
    <PopoverContent aria-label={label}>{picker}</PopoverContent>
  </Popover>;
}

function filterInput(draft: Draft, table: Table): Draft {
  if (draft.args) return { ...draft, args: draft.args.map((child) => filterInput(child, table)) };
  const field = table.fields.find((entry) => entry.id === draft.field);
  if (!field || !draft.op || draft.all || presence.includes(draft.op)) return draft;
  const parse = (value: unknown) => {
    if (!(value instanceof OperandText)) return value;
    try {
      return parseInput(field, value.text);
    } catch {
      return undefined;
    }
  };
  if (lists.includes(draft.op)) return { ...draft, values: draft.values?.map(parse) };
  if (draft.op === "range") return { ...draft, start: parse(draft.start), end: parse(draft.end) };
  return { ...draft, value: parse(draft.value) };
}

function compactValidFilter(draft: Draft, table: Table): Filter | null {
  if (draft.args) {
    const validChildren = draft.args
      .map((child) => compactValidFilter(child, table))
      .filter((child): child is Filter => child !== null);
    if (validChildren.length === 0) return null;
    if (draft.op === "not") {
      return { op: "not", args: [validChildren[0]] };
    }
    if (validChildren.length === 1) return validChildren[0];
    return { op: draft.op === "or" ? "or" : "and", args: validChildren };
  }
  if (!validFilter(draft, table)) return null;
  return filterInput(draft, table) as Filter;
}

function filterToDraftList(filter?: Filter): { joinOp: "and" | "or"; rows: Draft[]; wrappedNot: boolean } {
  if (!filter || "all" in filter) return { joinOp: "and", rows: [{}], wrappedNot: false };
  if ("args" in filter) {
    if (filter.op === "not") {
      return { joinOp: "and", rows: [filter as Draft], wrappedNot: true };
    }
    return {
      joinOp: filter.op === "or" ? "or" : "and",
      rows: filter.args.length > 0 ? filter.args.map((child) => ({ ...(child as Draft) })) : [{}],
      wrappedNot: false,
    };
  }
  return { joinOp: "and", rows: [{ ...(filter as Draft) }], wrappedNot: false };
}

function Condition({
  table,
  view,
  draft,
  change,
  remove,
  depth = 0,
  compact = false,
  inlineValues = false,
  horizontal = false,
  canRemove = true,
  refs,
  resolvedLabels,
  onResolveLabel,
}: {
  table: Table;
  view: View;
  draft: Draft;
  change: (next: Draft) => void;
  remove: () => void;
  depth?: number;
  compact?: boolean;
  inlineValues?: boolean;
  horizontal?: boolean;
  canRemove?: boolean;
  refs?: WorkspaceRefs;
  resolvedLabels?: Record<string, string>;
  onResolveLabel?: (id: string, title: string) => void;
}) {
  const field = table.fields.find((entry) => entry.id === draft.field),
    op = draft.op ?? "";
  const operators = field?.operators.filter(operator => operator !== "text.search" || field.fullTextSelected) ?? [];
  const changeOperator = (value: string) => { if (field) change({ field: field.id, op: value }); };

  if (draft.args) {
    return (
      <fieldset className="grid min-w-0 gap-1.5 rounded-control border border-border/70 bg-muted/20 p-2">
        <div className="flex flex-wrap items-center gap-1">
          {draft.op !== "not" && (
            <ChoiceMenu
              label={viewText("Group")}
              value={op}
              choices={["and", "or"].map(value => ({ value, label: fieldTerm(value) }))}
              change={value => change({ ...draft, op: value })}
            />
          )}
          {depth === 0 && (
            <Button
              type="button"
              size="sm"
              variant={op === "not" ? "secondary" : "ghost"}
              className="h-7 px-2 text-xs"
              aria-label={fieldTerm("not")}
              aria-pressed={op === "not"}
              onClick={() => change(op === "not" && draft.args?.length === 1 ? draft.args[0] : { op: "not", args: [draft] })}
            >
              {fieldTerm("not")}
            </Button>
          )}
          <Button
            type="button"
            variant="ghost"
            size="icon-sm"
            aria-label={viewText("Remove")}
            className="ml-auto size-6 text-muted-foreground hover:text-destructive"
            onClick={remove}
          >
            <X className="size-3.5" aria-hidden />
          </Button>
        </div>
        {draft.args.map((child, index) => (
          <Condition
            key={`${index}:${child.field}:${child.op}`}
            table={table}
            view={view}
            draft={child}
            depth={depth + 1}
            inlineValues={inlineValues}
            horizontal={horizontal}
            refs={refs}
            resolvedLabels={resolvedLabels}
            onResolveLabel={onResolveLabel}
            change={(next) =>
              change({
                ...draft,
                args: draft.args!.map((old, position) => (position === index ? next : old)),
              })
            }
            remove={() =>
              change({ ...draft, args: draft.args!.filter((_, position) => index !== position) })
            }
          />
        ))}
        {(op !== "not" || !draft.args.length) && (
          <Button
            type="button"
            variant="ghost"
            size="sm"
            className="h-7 justify-start gap-1 px-2 text-xs text-muted-foreground"
            onClick={() => change({ ...draft, args: [...draft.args!, {}] })}
          >
            <Plus className="size-3" aria-hidden />
            {viewText("Add")} {viewText("Condition")}
          </Button>
        )}
      </fieldset>
    );
  }

  const fieldChoices = [
    ...(!field && draft.field ? [{ value: draft.field, label: `${draft.field} · ${viewText("MissingField")}` }] : []),
    ...table.fields.map(item => ({
      value: item.id,
      label: `${item.name}${view.view.hidden.includes(item.id) ? ` · ${viewText("Hidden")}` : ""}`,
      icon: <FieldIcon kind={item.kind} className="size-3.5 text-muted-foreground" />,
    })),
  ];

  const renderValueControls = () => {
    if (!field || !op || presence.includes(op)) return null;
    if (lists.includes(op) && inlineValues && optionKind(field.kind)) {
      return (
        <InlineOptionValue
          field={field}
          selected={(draft.values ?? []).filter((value): value is string => typeof value === "string")}
          multiple
          change={value => {
            const values = draft.values ?? [];
            change({ ...draft, values: values.includes(value) ? values.filter(item => item !== value) : [...values, value] });
          }}
        />
      );
    }
    if (lists.includes(op)) {
      return (
        <div className="flex flex-wrap items-center gap-1">
          {(draft.values ?? []).map((value, index) => (
            <div key={index} className="flex items-center gap-1">
              <Operand
                field={field}
                op={op}
                value={value}
                label={`${viewText("Value")} ${index + 1}`}
                inline={inlineValues}
                refs={refs}
                resolvedLabels={resolvedLabels}
                onResolveLabel={onResolveLabel}
                change={(val) =>
                  change({
                    ...draft,
                    values: draft.values!.map((old, at) => (at === index ? val : old)),
                  })
                }
              />
              <Button
                type="button"
                variant="ghost"
                size="icon-sm"
                aria-label={viewText("Remove")}
                className="size-6 text-muted-foreground hover:text-destructive"
                onClick={() =>
                  change({ ...draft, values: draft.values!.filter((_, at) => at !== index) })
                }
              >
                <X className="size-3" aria-hidden />
              </Button>
            </div>
          ))}
          <Button
            type="button"
            variant="ghost"
            size="sm"
            className="h-7 px-2 text-xs text-muted-foreground"
            onClick={() => change({ ...draft, values: [...(draft.values ?? []), undefined] })}
          >
            {viewText("Add")} {viewText("Value")}
          </Button>
        </div>
      );
    }
    return (
      <div className="flex min-w-0 flex-1 flex-wrap items-center gap-1">
        {(op === "range" ? (["start", "end"] as const) : (["value"] as const)).map((part) => (
          <Operand
            key={`${field.id}:${op}:${part}`}
            field={field}
            op={op}
            value={draft[part]}
            label={viewText(part === "start" ? "Start" : part === "end" ? "End" : "Value")}
            inline={inlineValues}
            refs={refs}
            resolvedLabels={resolvedLabels}
            onResolveLabel={onResolveLabel}
            change={(value) => change({ ...draft, [part]: value })}
          />
        ))}
      </div>
    );
  };

  if (horizontal && !compact) {
    return (
      <div data-filter-rule-row="" className="flex min-w-0 flex-wrap items-center gap-1.5">
        <ChoiceMenu
          label={viewText("Field")}
          value={draft.field ?? ""}
          choices={fieldChoices}
          className="min-w-[120px] max-w-[160px]"
          change={value => {
            const nextField = table.fields.find(item => item.id === value);
            const firstOp = nextField?.operators.find(o => o !== "text.search" || nextField.fullTextSelected);
            change({ field: value, ...(firstOp ? { op: firstOp } : {}) });
          }}
        />
        {field && (
          <ChoiceMenu
            label={viewText("Operator")}
            value={op}
            choices={operators.map(operator => ({ value: operator, label: fieldTerm(operator) }))}
            className="min-w-[96px]"
            change={changeOperator}
          />
        )}
        {renderValueControls()}
        {canRemove && (
          <Button
            type="button"
            variant="ghost"
            size="icon-sm"
            aria-label={viewText("Remove")}
            className="ml-auto size-7 shrink-0 text-muted-foreground hover:text-destructive"
            onClick={remove}
          >
            <X className="size-3.5" aria-hidden />
          </Button>
        )}
      </div>
    );
  }

  return (
    <fieldset className={`grid min-w-0 ${compact ? "" : "gap-1.5"}`}>
      {compact && field ? (
        <div className="flex min-w-0 items-center gap-1.5 px-1 pt-0.5 pb-2 text-sm text-muted-foreground">
          <span className="truncate" title={field.name}>{field.name}</span>
          <ChoiceMenu compact label={viewText("Operator")} value={op} choices={operators.map(operator => ({ value: operator, label: operator === "is" ? fieldTerm(operator).toLocaleLowerCase() : fieldTerm(operator) }))} change={changeOperator} />
          <DropdownMenu modal={false}>
            <DropdownMenuTrigger asChild><Button variant="ghost" size="icon-sm" className="ml-auto size-6" aria-label={viewText("MoreActions")}><MoreHorizontal className="size-3.5" /></Button></DropdownMenuTrigger>
            <DropdownMenuContent align="end">
              <DropdownMenuItem onSelect={() => change({})}>{viewText("ChangeProperty")}</DropdownMenuItem>
              {depth === 0 && <DropdownMenuItem onSelect={() => change({ op: "not", args: [draft] })}>{fieldTerm("not")}</DropdownMenuItem>}
              <DropdownMenuItem destructive onSelect={remove}><Trash2 />{viewText("Remove")}</DropdownMenuItem>
            </DropdownMenuContent>
          </DropdownMenu>
        </div>
      ) : (
        <ChoiceMenu label={viewText("Field")} value={draft.field ?? ""} choices={fieldChoices} change={value => change({ field: value })} />
      )}
      {field && !compact && <ChoiceMenu label={viewText("Operator")} value={op} choices={operators.map(operator => ({ value: operator, label: fieldTerm(operator) }))} change={changeOperator} />}
      {renderValueControls()}
    </fieldset>
  );
}

function filterAt(filter: Filter, path: number[]): Filter {
  return path.length && "args" in filter ? filterAt(filter.args[path[0]], path.slice(1)) : filter;
}

function replaceFilter(filter: Filter, path: number[], replacement: Filter | null): Filter | null {
  if (!path.length) return replacement;
  if (!("args" in filter)) return filter;
  const args = filter.args.flatMap((child, index) => {
    if (index !== path[0]) return [child];
    const next = replaceFilter(child, path.slice(1), replacement);
    return next ? [next] : [];
  });
  if (!args.length) return null;
  if (args.length === 1 && filter.op !== "not") return args[0];
  return { ...filter, args };
}

export function FilterToolbar({
  table,
  view,
  tools,
  request,
  onRequestHandled,
  totalCount,
  unfilteredTotal,
}: {
  table: Table;
  view: View;
  tools: Tools;
  request?: { field?: string; anchor?: HTMLElement };
  onRequestHandled?: () => void;
  totalCount?: number;
  unfilteredTotal?: number;
}) {
  const refs = useWorkspaceRefs();
  const [open, setOpen] = useState(false);
  const [joinOp, setJoinOp] = useState<"and" | "or">("and");
  const [rows, setRows] = useState<Draft[]>([]);
  const [resolvedLabels, setResolvedLabels] = useState<Record<string, string>>({});
  const [anchor, setAnchor] = useState<HTMLElement>();
  const currentFilter = useRef(view.view.filter);
  const apply = useRef(tools.patchView);
  const rowsRef = useRef(rows);
  const joinOpRef = useRef(joinOp);
  const busyRef = useRef(tools.busy);
  const queuedFilterRef = useRef<{ filter: Filter | null } | undefined>(undefined);
  currentFilter.current = view.view.filter;
  apply.current = tools.patchView;
  rowsRef.current = rows;
  joinOpRef.current = joinOp;
  busyRef.current = tools.busy;

  const initFromView = (extraField?: string) => {
    const parsed = filterToDraftList(view.view.filter);
    setJoinOp(parsed.joinOp);
    if (extraField) {
      const hasExisting = Boolean(view.view.filter);
      const nextField = table.fields.find(item => item.id === extraField);
      const firstOp = nextField?.operators.find(o => o !== "text.search" || nextField.fullTextSelected);
      const newRule: Draft = { field: extraField, ...(firstOp ? { op: firstOp } : {}) };
      setRows(hasExisting ? [...parsed.rows, newRule] : [newRule]);
    } else {
      setRows(parsed.rows);
    }
  };

  useEffect(() => {
    if (!request) return;
    initFromView(request.field);
    setAnchor(request.anchor);
    setOpen(true);
    onRequestHandled?.();
  }, [request]);

  useEffect(() => {
    if (!open || rows.length === 0) return;
    const missing = collectUnresolvedRefURIs(rows, table, refs, resolvedLabels);
    if (missing.length === 0) return;
    const controller = new AbortController();
    void resolveWorkspaceRefs(missing.map((item) => item.uri), controller.signal)
      .then((fetched) => {
        if (controller.signal.aborted) return;
        const updates: Record<string, string> = {};
        for (const item of missing) {
          if (item.kind === "relation" && fetched.rows?.[item.id]?.title) {
            updates[item.id] = fetched.rows[item.id].title;
          } else if (item.kind === "file" && fetched.files?.[item.id]?.path) {
            const p = fetched.files[item.id].path;
            updates[item.id] = p.split("/").at(-1) || p;
          } else if (item.kind === "identity" && fetched.identities?.[item.id]?.name) {
            updates[item.id] = fetched.identities[item.id].name;
          }
        }
        if (Object.keys(updates).length > 0) {
          setResolvedLabels((prev) => ({ ...prev, ...updates }));
        }
      })
      .catch(() => {});
    return () => controller.abort();
  }, [open, refs, resolvedLabels, rows, table]);

  const flushPendingDraft = () => {
    const currentRows = rowsRef.current;
    if (currentRows.length === 0) return;
    const combined: Draft = currentRows.length === 1 ? currentRows[0] : { op: joinOpRef.current, args: currentRows };
    const nextFilter = compactValidFilter(combined, table);
    const hasAnyIncomplete = currentRows.some((r) => !validFilter(r, table));
    if (hasAnyIncomplete && !nextFilter) return;
    if (busyRef.current) {
      queuedFilterRef.current = { filter: nextFilter };
      return;
    }
    queuedFilterRef.current = undefined;
    if (!nextFilter && !currentFilter.current) return;
    if (sameCell(nextFilter ?? undefined, currentFilter.current)) return;
    apply.current({ filter: nextFilter });
  };

  const commitRows = (nextRows: Draft[], nextJoinOp: "and" | "or") => {
    const combined: Draft = nextRows.length === 1 ? nextRows[0] : { op: nextJoinOp, args: nextRows };
    const nextFilter = compactValidFilter(combined, table);
    if (busyRef.current) {
      queuedFilterRef.current = { filter: nextFilter };
      return;
    }
    queuedFilterRef.current = undefined;
    if (sameCell(nextFilter ?? undefined, currentFilter.current)) return;
    apply.current({ filter: nextFilter });
  };

  useEffect(() => {
    if (tools.busy) return;
    const queued = queuedFilterRef.current;
    if (!queued) return;
    queuedFilterRef.current = undefined;
    if (!queued.filter && !currentFilter.current) return;
    if (sameCell(queued.filter ?? undefined, currentFilter.current)) return;
    apply.current({ filter: queued.filter });
  }, [tools.busy, view.viewETag]);

  useEffect(() => {
    if (!open || rows.length === 0 || tools.busy) return;
    const combined: Draft = rows.length === 1 ? rows[0] : { op: joinOp, args: rows };
    const nextFilter = compactValidFilter(combined, table);
    if (!nextFilter && !currentFilter.current) return;
    if (sameCell(nextFilter ?? undefined, currentFilter.current)) return;
    const hasAnyIncomplete = rows.some((r) => !validFilter(r, table));
    if (hasAnyIncomplete && !nextFilter) return;
    const timer = window.setTimeout(() => {
      queuedFilterRef.current = undefined;
      apply.current({ filter: nextFilter });
    }, 200);
    return () => window.clearTimeout(timer);
  }, [rows, joinOp, open, table, tools.busy]);

  const activeCount = countFilterLeaves(view.view.filter);
  const rememberLabel = (id: string, title: string) => {
    setResolvedLabels((prev) => (prev[id] === title ? prev : { ...prev, [id]: title }));
  };

  return <div className="inline-flex items-center">
    <Popover open={open} onOpenChange={value => {
      if (!value) flushPendingDraft();
      setOpen(value);
      if (value) {
        if (rows.length === 0) initFromView();
      } else {
        setRows([]);
      }
    }}>
      {anchor && open && <PopoverPrimitive.Anchor virtualRef={{ current: anchor }} />}
      <PopoverTrigger asChild>
        <Button
          variant="ghost"
          size="sm"
          className={`h-7 gap-1.5 px-2 text-xs font-medium ${activeCount > 0 ? "bg-primary-soft/70 text-primary hover:bg-primary-soft" : "text-muted-foreground hover:text-foreground"}`}
          disabled={tools.busy}
          aria-label={viewText("Filter")}
          title={viewText("Filter")}
          onClick={() => setAnchor(undefined)}
        >
          <ListFilter className="size-3.5 shrink-0" aria-hidden />
          <span className="@max-[1120px]/table-bar:hidden">{viewText("Filter")}</span>
          {activeCount > 0 && <span data-filter-active-count="" className="text-[11px] font-semibold tabular-nums">{activeCount}</span>}
        </Button>
      </PopoverTrigger>
      <PopoverContent
        aria-label={viewText("Filter")}
        align={anchor ? "start" : "end"}
        className="max-h-[min(70vh,34rem)] w-[min(560px,calc(100vw-2rem))] overflow-y-auto p-3"
        onCloseAutoFocus={event => { if (anchor) { event.preventDefault(); anchor.focus({ preventScroll: true }); } }}
      >
        <div className="grid gap-2.5">
          <div className="flex items-center justify-between gap-2 border-b border-border/60 pb-1.5">
            <div className="flex items-center gap-2">
              <span className="text-xs font-semibold text-foreground">{viewText("Filter")}</span>
              {totalCount !== undefined && activeCount > 0 && (
                <span data-filter-match-count="" className="rounded-chip bg-muted px-1.5 py-0.5 text-[11px] text-muted-foreground tabular">
                  {unfilteredTotal !== undefined && unfilteredTotal >= totalCount
                    ? formatMessage(wt("FilterCountOfTotal"), {
                        count: new Intl.NumberFormat(workspaceLocale()).format(totalCount),
                        total: new Intl.NumberFormat(workspaceLocale()).format(unfilteredTotal),
                      })
                    : formatMessage(wt("FilterCountMatching"), { count: totalCount })}
                </span>
              )}
            </div>
            {view.view.filter && (
              <button
                type="button"
                disabled={tools.busy}
                onClick={() => {
                  queuedFilterRef.current = undefined;
                  tools.patchView({ filter: null });
                  setRows([{}]);
                  setJoinOp("and");
                }}
                className="text-xs text-muted-foreground hover:text-destructive"
              >
                {wt("ClearAll")}
              </button>
            )}
          </div>

          <div className="grid gap-2">
            {rows.map((rowDraft, index) => (
              <div key={index} className="flex min-w-0 items-start gap-1.5">
                {rows.length > 1 && (
                  <div className="w-12 shrink-0 pt-0.5">
                    {index === 0 ? (
                      <span className="inline-flex h-6 items-center px-1.5 text-[11px] text-muted-foreground">
                        {wt("FilterWhen")}
                      </span>
                    ) : index === 1 ? (
                      <ChoiceMenu
                        compact
                        label={viewText("Group")}
                        value={joinOp}
                        choices={[
                          { value: "and", label: wt("FilterJoinAnd") },
                          { value: "or", label: wt("FilterJoinOr") },
                        ]}
                        change={(val) => {
                          const next = val === "or" ? "or" : "and";
                          setJoinOp(next);
                        }}
                      />
                    ) : (
                      <span className="inline-flex h-6 items-center px-1.5 text-[11px] text-muted-foreground">
                        {wt(joinOp === "or" ? "FilterJoinOr" : "FilterJoinAnd")}
                      </span>
                    )}
                  </div>
                )}
                <div className="min-w-0 flex-1">
                  <Condition
                    table={table}
                    view={view}
                    draft={rowDraft}
                    horizontal
                    canRemove={rows.length > 1 || Boolean(rowDraft.field || rowDraft.op || view.view.filter)}
                    refs={refs}
                    resolvedLabels={resolvedLabels}
                    onResolveLabel={rememberLabel}
                    change={(next) =>
                      setRows((prev) => prev.map((item, at) => (at === index ? next : item)))
                    }
                    remove={() => {
                      const nextRows = rows.filter((_, at) => at !== index);
                      const fallback = nextRows.length > 0 ? nextRows : [{}];
                      setRows(fallback);
                      commitRows(nextRows, joinOp);
                    }}
                  />
                </div>
              </div>
            ))}
          </div>

          <div className="flex flex-wrap items-center justify-between gap-1 border-t border-border/60 pt-2">
            <div className="flex flex-wrap items-center gap-1">
              <Button
                type="button"
                variant="ghost"
                size="sm"
                className="h-7 gap-1 px-2 text-xs text-muted-foreground hover:text-foreground"
                onClick={() => setRows((prev) => [...prev, {}])}
              >
                <Plus className="size-3.5" aria-hidden />
                {wt("AddCondition")}
              </Button>
              <Button
                type="button"
                variant="ghost"
                size="sm"
                className="h-7 gap-1 px-2 text-xs text-muted-foreground hover:text-foreground"
                onClick={() => setRows((prev) => [...prev, { op: "and", args: [{}, {}] }])}
              >
                <Plus className="size-3.5" aria-hidden />
                {viewText("AddFilterGroup")}
              </Button>
            </div>
            <Button
              type="button"
              variant="ghost"
              size="sm"
              className="h-7 px-2 text-xs text-muted-foreground"
              onClick={() => { flushPendingDraft(); setOpen(false); setRows([]); }}
            >
              {viewText("Close")}
            </Button>
          </div>
        </div>
      </PopoverContent>
    </Popover>
    {activeCount > 0 && (
      <Button
        type="button"
        variant="ghost"
        size="icon-sm"
        aria-label={wt("ClearFilter")}
        title={wt("ClearFilter")}
        disabled={tools.busy}
        className="size-6 text-primary/70 hover:text-destructive"
        onClick={() => {
          queuedFilterRef.current = undefined;
          tools.patchView({ filter: null });
        }}
      >
        <X className="size-3" aria-hidden />
      </Button>
    )}
  </div>;
}

export function FilterChip({ table, view, tools, path, label }: { table: Table; view: View; tools: Tools; path: number[]; label: string }) {
  const [open, setOpen] = useState(false);
  const current = view.view.filter && filterAt(view.view.filter, path);
  const [draft, setDraft] = useState<Draft>(current ?? {});
  useEffect(() => setDraft(current ?? {}), [view.viewETag]);
  function change(next: Draft) {
    setDraft(next);
    if (!validFilter(next, table) || !view.view.filter) return;
    const filter = replaceFilter(view.view.filter, path, filterInput(next, table) as Filter);
    if (!sameCell(filter, view.view.filter)) tools.patchView({ filter });
  }
  function remove() {
    if (view.view.filter) tools.patchView({ filter: replaceFilter(view.view.filter, path, null) });
  }
  const field = current && "field" in current ? table.fields.find(field => field.id === current.field) : undefined;
  return <Popover open={open} onOpenChange={setOpen}>
    <PopoverTrigger asChild><button type="button" aria-label={label} className="inline-flex h-[26px] min-w-0 items-center gap-1 rounded-pill bg-primary-soft px-2 text-sm text-primary hover:brightness-95"><span className="truncate">{field && label.startsWith(`${field.name}: `) ? <>{field.name}: <b className="font-semibold">{label.slice(field.name.length + 2)}</b></> : label}</span><ChevronDown aria-hidden="true" className="size-3.5 shrink-0" /></button></PopoverTrigger>
    <PopoverContent align="start" sideOffset={4} className="max-h-[min(70vh,32rem)] w-[280px] overflow-y-auto p-[5px]" onOpenAutoFocus={event => { event.preventDefault(); (event.target as HTMLElement).focus({ preventScroll: true }); }}>
      <Condition table={table} view={view} draft={draft} change={change} remove={() => { remove(); setOpen(false); }} depth={path.length} compact={!!field} inlineValues />
    </PopoverContent>
  </Popover>;
}

function sortDirectionLabels(kind?: string): { asc: string; desc: string } {
  if (kind === "date" || kind === "createdAt" || kind === "updatedAt") {
    return { asc: wt("SortDirDateAsc"), desc: wt("SortDirDateDesc") };
  }
  if (kind === "number") {
    return { asc: wt("SortDirNumberAsc"), desc: wt("SortDirNumberDesc") };
  }
  return { asc: wt("SortDirTextAsc"), desc: wt("SortDirTextDesc") };
}

export function SortPopover({ table, view, tools }: { table: Table; view: View; tools: Tools }) {
  const [open, setOpen] = useState(false), [dragging, setDragging] = useState<string>();
  const sort = view.view.sort;
  function update(next: typeof sort) {
    if (!tools.busy && !sameCell(next, sort)) tools.patchView({ sort: next });
  }
  function move(field: string, target?: string) {
    const ids = sort.map(item => item.field), moved = moveBefore(ids, field, target);
    update(moved.map(id => sort.find(item => item.field === id)!));
  }
  const available = table.fields.filter(field => field.sortable && !sort.some(item => item.field === field.id));
  return <Popover open={open} onOpenChange={setOpen}>
    <PopoverTrigger asChild>
      <Button
        variant="ghost"
        size="sm"
        className={`h-7 gap-1.5 px-2 text-xs font-medium ${sort.length ? "bg-primary-soft/70 text-primary hover:bg-primary-soft" : "text-muted-foreground hover:text-foreground"}`}
        disabled={tools.busy}
        aria-label={viewText("Sort")}
        title={viewText("Sort")}
      >
        <ArrowUpDown className="size-3.5 shrink-0" aria-hidden />
        <span className="@max-[1120px]/table-bar:hidden">{viewText("Sort")}</span>
        {sort.length > 0 && <span className="text-[11px] font-semibold tabular-nums">{sort.length}</span>}
      </Button>
    </PopoverTrigger>
    <PopoverContent align="end" className="w-80 max-w-[calc(100vw-1rem)] max-h-[min(70vh,32rem)] overflow-y-auto p-2.5">
      <div className="grid gap-2">
        <div className="flex items-center justify-between gap-2 border-b border-border/60 pb-1">
          <span className="text-xs font-semibold text-foreground">{viewText("Sort")}</span>
          {sort.length > 0 && (
            <button
              type="button"
              disabled={tools.busy}
              onClick={() => update([])}
              className="text-xs text-muted-foreground hover:text-destructive"
            >
              {wt("ClearAll")}
            </button>
          )}
        </div>
        {sort.map((item, index) => {
          const fieldObj = table.fields.find(field => field.id === item.field);
          const fieldName = fieldObj?.name ?? item.field;
          const dirs = sortDirectionLabels(fieldObj?.kind);
          return (
            <div
              key={item.field}
              draggable
              tabIndex={0}
              onDragStart={() => setDragging(item.field)}
              onDragOver={event => event.preventDefault()}
              onDrop={() => { if (dragging) move(dragging, item.field); setDragging(undefined); }}
              onKeyDown={event => {
                if (!event.altKey) return;
                if (event.key === "ArrowUp" && index > 0) {
                  event.preventDefault();
                  move(item.field, sort[index - 1]?.field);
                } else if (event.key === "ArrowDown" && index < sort.length - 1) {
                  event.preventDefault();
                  move(item.field, sort[index + 2]?.field);
                }
              }}
              className="flex min-w-0 items-center gap-1.5 rounded-control border border-border/70 bg-background/60 px-1.5 py-1 focus-visible:ring-2 focus-visible:ring-ring"
            >
              <GripVertical aria-hidden="true" className="size-3.5 shrink-0 cursor-grab text-muted-foreground" />
              {fieldObj && <FieldIcon kind={fieldObj.kind} className="size-3.5 shrink-0 text-muted-foreground" />}
              <span className="min-w-0 flex-1 truncate text-xs font-medium">{fieldName}</span>
              <div role="group" aria-label={fieldName} className="inline-flex shrink-0 rounded-control border bg-muted/40 p-0.5">
                <button
                  type="button"
                  aria-label={dirs.asc}
                  aria-pressed={!item.desc}
                  disabled={tools.busy}
                  onClick={() => {
                    if (item.desc) update(sort.map(entry => entry.field === item.field ? { ...entry, desc: false } : entry));
                  }}
                  className={`inline-flex h-5 items-center gap-0.5 rounded-[4px] px-1.5 text-[11px] font-medium whitespace-nowrap transition-colors ${!item.desc ? "bg-background text-foreground shadow-xs" : "text-muted-foreground hover:text-foreground"}`}
                >
                  <ArrowUp className="size-3 shrink-0" aria-hidden />
                  <span>{dirs.asc}</span>
                </button>
                <button
                  type="button"
                  aria-label={dirs.desc}
                  aria-pressed={Boolean(item.desc)}
                  disabled={tools.busy}
                  onClick={() => {
                    if (!item.desc) update(sort.map(entry => entry.field === item.field ? { ...entry, desc: true } : entry));
                  }}
                  className={`inline-flex h-5 items-center gap-0.5 rounded-[4px] px-1.5 text-[11px] font-medium whitespace-nowrap transition-colors ${item.desc ? "bg-background text-foreground shadow-xs" : "text-muted-foreground hover:text-foreground"}`}
                >
                  <ArrowDown className="size-3 shrink-0" aria-hidden />
                  <span>{dirs.desc}</span>
                </button>
              </div>
              <Button
                size="icon-sm"
                variant="ghost"
                className="size-6 shrink-0 text-muted-foreground hover:text-destructive"
                aria-label={`${viewText("Remove")} ${fieldName}`}
                disabled={tools.busy}
                onClick={() => update(sort.filter(entry => entry.field !== item.field))}
              >
                <X className="size-3.5" aria-hidden />
              </Button>
            </div>
          );
        })}
        <TableSelect
          aria-label={viewText("AddSort")}
          placeholder={viewText("AddSort")}
          value=""
          size="sm"
          searchable
          disabled={tools.busy || !available.length}
          options={available.map(field => ({
            value: field.id,
            label: field.name,
            icon: <FieldIcon kind={field.kind} className="size-3.5" />,
          }))}
          onChange={fieldID => {
            if (fieldID) update([...sort, { field: fieldID }]);
          }}
        />
      </div>
    </PopoverContent>
  </Popover>;
}

function ViewFieldVisibilityList({
  table,
  order,
  hidden,
  disabled,
  onReorder,
  onToggleVisible,
  onEditField,
  visibleLabel,
  upLabel,
  downLabel,
  textButtons = false,
  compact = false,
  filterQuery = "",
}: {
  table: Table;
  order: string[];
  hidden: string[];
  disabled?: boolean;
  onReorder: (nextOrder: string[]) => void;
  onToggleVisible: (nextHidden: string[]) => void;
  onEditField?: (fieldID: string) => void;
  visibleLabel: (name: string) => string;
  upLabel: (name: string) => string;
  downLabel: (name: string) => string;
  textButtons?: boolean;
  compact?: boolean;
  filterQuery?: string;
}) {
  const [dragging, setDragging] = useState<string>();
  const normalizedQuery = filterQuery.trim().toLowerCase();
  function reorder(from: string, target?: string) {
    const next = moveBefore(order, from, target);
    if (!disabled && !sameCell(next, order)) onReorder(next);
  }
  function toggle(id: string, show: boolean) {
    const next = show ? hidden.filter(item => item !== id) : [...hidden, id];
    if (!disabled && !sameCell(next, hidden)) onToggleVisible(next);
  }
  return (
    <div className="grid gap-0.5">
      {order.map((id, index) => {
        const field = table.fields.find(item => item.id === id);
        if (!field) return null;
        if (normalizedQuery && !field.name.toLowerCase().includes(normalizedQuery)) return null;
        return (
          <div
            key={id}
            draggable={!disabled && !normalizedQuery}
            tabIndex={compact ? 0 : undefined}
            onDragStart={() => setDragging(id)}
            onDragOver={event => event.preventDefault()}
            onDrop={() => { if (dragging) reorder(dragging, id); setDragging(undefined); }}
            onKeyDown={event => {
              if (!event.altKey || disabled || normalizedQuery) return;
              if (event.key === "ArrowUp" && index > 0) {
                event.preventDefault();
                reorder(id, order[index - 1]);
              } else if (event.key === "ArrowDown" && index < order.length - 1) {
                event.preventDefault();
                reorder(id, order[index + 2]);
              }
            }}
            className="group/vis flex items-center gap-2 rounded-control px-1.5 py-1 hover:bg-muted focus-visible:ring-2 focus-visible:ring-ring"
          >
            <GripVertical aria-hidden="true" className="size-3.5 shrink-0 cursor-grab text-muted-foreground/70" />
            <span className="min-w-0 flex-1 truncate text-sm">
              <FieldIcon className="mr-1.5 inline-block size-3.5 text-faint" kind={field.kind} />
              {field.name}
            </span>
            {onEditField && (
              <Button
                type="button"
                size="icon-sm"
                variant="ghost"
                aria-label={`${wt("EditField")} ${field.name}`}
                title={wt("EditField")}
                disabled={disabled}
                onClick={() => onEditField(field.id)}
                className="size-6 shrink-0 text-muted-foreground opacity-0 transition-opacity hover:text-foreground focus-visible:opacity-100 group-hover/vis:opacity-100"
              >
                <Settings2 className="size-3.5" aria-hidden />
              </Button>
            )}
            {table.primary === field.id ? (
              <span
                data-primary-field-badge=""
                className="shrink-0 rounded-pill bg-muted px-1.5 py-0.5 text-[11px] font-medium text-muted-foreground"
              >
                {wt("PrimaryBadge")}
              </span>
            ) : (
              <Switch
                aria-label={visibleLabel(field.name)}
                checked={!hidden.includes(id)}
                disabled={disabled}
                className={compact ? "scale-[0.85]" : undefined}
                onCheckedChange={checked => toggle(id, checked === true)}
              />
            )}
            {!compact && (textButtons ? (
              <>
                <Button disabled={disabled || index === 0} onClick={() => reorder(id, order[index - 1])}>
                  {upLabel(field.name)}
                </Button>
                <Button disabled={disabled || index === order.length - 1} onClick={() => reorder(id, order[index + 2])}>
                  {downLabel(field.name)}
                </Button>
              </>
            ) : (
              <>
                <Button size="icon-sm" variant="ghost" aria-label={upLabel(field.name)} disabled={disabled || index === 0} onClick={() => reorder(id, order[index - 1])}><ArrowUp /></Button>
                <Button size="icon-sm" variant="ghost" aria-label={downLabel(field.name)} disabled={disabled || index === order.length - 1} onClick={() => reorder(id, order[index + 2])}><ArrowDown /></Button>
              </>
            ))}
          </div>
        );
      })}
    </div>
  );
}

export { TableSettings } from "./table-settings";

export function NewFieldPopover({
  table,
  tools,
  trigger,
  keepPanel = false,
  onCreated,
}: {
  table: Table;
  tools: Tools;
  trigger: React.ReactNode;
  keepPanel?: boolean;
  onCreated?: () => void;
}) {
  const [open, setOpen] = useState(false);
  const [name, setName] = useState("");
  const [description, setDescription] = useState("");
  const [kind, setKind] = useState<Kind>("text");
  const [typeQuery, setTypeQuery] = useState("");
  const [relationTarget, setRelationTarget] = useState<string>();
  const [draftOptions, setDraftOptions] = useState<Array<{ key: number; name: string; color: (typeof colors)[number] }>>([]);
  const optionKeyRef = useRef(1);

  const clean = normalizeSchemaName(name);
  const duplicate = Boolean(clean && table.fields.some((f) => f.name === clean));
  const isOptionField = kind === "select" || kind === "multiSelect";
  const isSystemField = kind === "createdAt" || kind === "updatedAt" || kind === "createdBy" || kind === "updatedBy";
  const filteredGroups = useMemo(() => {
    const q = typeQuery.trim().toLowerCase();
    return FIELD_TYPE_GROUPS.map((group) => ({
      ...group,
      kinds: group.kinds.filter(
        (k) => !q || k.toLowerCase().includes(q) || tableFieldTerm(k).toLowerCase().includes(q),
      ),
    })).filter((group) => group.kinds.length > 0);
  }, [typeQuery]);

  const addDraftOption = () => {
    const key = optionKeyRef.current++;
    const color = colors[(key - 1) % colors.length] ?? "default";
    setDraftOptions((prev) => [...prev, { key, name: "", color }]);
  };

  const resetForm = () => {
    setName("");
    setDescription("");
    setKind("text");
    setTypeQuery("");
    setRelationTarget(undefined);
    setDraftOptions([]);
  };

  const submit = () => {
    if (tools.busy || !clean || duplicate || (kind === "relation" && !relationTarget)) return;
    const preparedOptions = isOptionField
      ? draftOptions
          .map((item) => ({ name: normalizeSchemaName(item.name), color: item.color }))
          .filter((item) => Boolean(item.name))
      : [];
    const config: Schemas["http.TableConfigInput"] | undefined =
      kind === "relation" && relationTarget
        ? { table: relationTarget }
        : preparedOptions.length > 0
          ? { options: preparedOptions }
          : undefined;
    const cleanDesc = description.trim();
    tools.add(
      undefined,
      undefined,
      {
        name: clean,
        kind,
        ...(cleanDesc ? { description: cleanDesc } : {}),
        ...(config ? { config } : {}),
      },
      { keepPanel },
    );
    setOpen(false);
    resetForm();
    onCreated?.();
  };

  return (
    <Popover
      open={open}
      onOpenChange={(next) => {
        setOpen(next);
        if (!next) {
          setTypeQuery("");
        }
      }}
    >
      <PopoverTrigger asChild>{trigger}</PopoverTrigger>
      <PopoverContent
        align="start"
        aria-label={wt("NewField")}
        data-new-field-popover=""
        className="@container/new-field w-[min(540px,calc(100vw-2rem))] overflow-hidden p-0"
      >
        <div className="grid grid-cols-1 @min-[480px]/new-field:grid-cols-[208px_minmax(0,1fr)]">
          <div className="flex max-h-[420px] flex-col border-b border-border-subtle @min-[480px]/new-field:border-r @min-[480px]/new-field:border-b-0">
            <div className="relative flex h-10 shrink-0 items-center border-b border-border-subtle px-2.5">
              <Search aria-hidden className="pointer-events-none absolute left-4 size-3.5 text-muted-foreground" />
              <Input
                aria-label={wt("SearchFieldTypes")}
                placeholder={wt("SearchFieldTypes")}
                value={typeQuery}
                onChange={(event) => setTypeQuery(event.target.value)}
                className="h-7 border-0 bg-transparent pl-6 text-xs shadow-none inset-ring-0 focus-visible:ring-0"
              />
            </div>
            <div role="listbox" aria-label={wt("FieldType")} className="min-h-0 flex-1 space-y-2 overflow-y-auto p-1.5">
              {filteredGroups.map((group) => (
                <div key={group.labelKey} className="space-y-0.5">
                  <div className="px-2 py-0.5 text-[11px] font-medium text-muted-foreground">
                    {wt(group.labelKey)}
                  </div>
                  {group.kinds.map((k) => {
                    const selected = kind === k;
                    return (
                      <button
                        key={k}
                        type="button"
                        role="option"
                        aria-selected={selected}
                        onClick={() => {
                          setKind(k);
                          if (k !== "relation") setRelationTarget(undefined);
                          if (k !== "select" && k !== "multiSelect") setDraftOptions([]);
                        }}
                        className={`flex h-7 w-full items-center gap-2 rounded-control px-2 text-left text-xs transition-colors ${selected ? "bg-selected font-medium text-foreground" : "text-foreground hover:bg-hover"}`}
                      >
                        <FieldIcon kind={k} className="size-3.5 shrink-0 text-muted-foreground" />
                        <span className="min-w-0 flex-1 truncate">{tableFieldTerm(k)}</span>
                        {selected && <Check className="size-3.5 shrink-0 text-foreground" aria-hidden />}
                      </button>
                    );
                  })}
                </div>
              ))}
              {filteredGroups.length === 0 && (
                <p className="px-2 py-3 text-center text-xs text-muted-foreground">{wt("NoMatches")}</p>
              )}
            </div>
          </div>

          <div className="flex min-w-0 flex-col">
            <div className="grid min-w-0 flex-1 gap-3.5 overflow-y-auto p-4">
              <div className="flex items-center gap-2">
                <span className="grid size-7 shrink-0 place-items-center rounded-control bg-muted text-muted-foreground">
                  <FieldIcon kind={kind} className="size-3.5" />
                </span>
                <div className="min-w-0">
                  <div className="truncate text-xs font-semibold text-foreground">{tableFieldTerm(kind)}</div>
                  <div className="text-[11px] text-muted-foreground">{wt("AddField")}</div>
                </div>
              </div>

              <div className="grid gap-1">
                <label className="text-xs font-medium text-muted-foreground">{wt("PropertyName")}</label>
                <Input
                  autoFocus
                  aria-label={wt("PropertyName")}
                  placeholder={wt("PropertyName")}
                  value={name}
                  onChange={(event) => setName(event.target.value)}
                  onKeyDown={(event) => {
                    if (event.key === "Enter" && !event.nativeEvent.isComposing) {
                      event.preventDefault();
                      submit();
                    }
                  }}
                />
                {duplicate && <p role="alert" className="text-xs text-destructive">{wt("DuplicateProperty")}</p>}
              </div>

              {isOptionField && (
                <div className="grid gap-1.5">
                  <span className="text-xs font-medium text-muted-foreground">{wt("FieldOptionsHeading")}</span>
                  <div className="grid gap-1.5">
                    {draftOptions.map((opt, idx) => {
                      const colorIdx = Math.max(0, colors.indexOf(opt.color));
                      return (
                        <div key={opt.key} className="flex items-center gap-1.5">
                          <button
                            type="button"
                            aria-label={`${wt("OptionColors")} ${idx + 1}`}
                            onClick={() => {
                              const nextColor = colors[(colorIdx + 1) % colors.length] ?? "default";
                              setDraftOptions((prev) =>
                                prev.map((entry) => (entry.key === opt.key ? { ...entry, color: nextColor } : entry)),
                              );
                            }}
                            className={`size-5 shrink-0 rounded-[5px] ${optionClasses[colorIdx] ?? optionClasses[0]}`}
                          />
                          <Input
                            aria-label={`${wt("FieldOptionsHeading")} ${idx + 1}`}
                            placeholder={wt("AddOption")}
                            value={opt.name}
                            onChange={(event) => {
                              const val = event.target.value;
                              setDraftOptions((prev) =>
                                prev.map((entry) => (entry.key === opt.key ? { ...entry, name: val } : entry)),
                              );
                            }}
                            className="h-7 flex-1 text-xs"
                          />
                          <Button
                            type="button"
                            size="icon-sm"
                            variant="ghost"
                            aria-label={wt("Remove")}
                            onClick={() => setDraftOptions((prev) => prev.filter((entry) => entry.key !== opt.key))}
                            className="size-6 shrink-0 text-muted-foreground hover:text-destructive"
                          >
                            <X className="size-3.5" aria-hidden />
                          </Button>
                        </div>
                      );
                    })}
                    <Button
                      type="button"
                      size="sm"
                      variant="ghost"
                      onClick={addDraftOption}
                      className="h-7 justify-start gap-1 px-1.5 text-xs text-muted-foreground hover:text-foreground"
                    >
                      <Plus className="size-3.5" aria-hidden />
                      {wt("AddOption")}
                    </Button>
                  </div>
                </div>
              )}

              {kind === "relation" && (
                <TablePickerCombobox
                  value={relationTarget}
                  currentTablePath={table.path}
                  onChange={setRelationTarget}
                />
              )}

              {!isSystemField && (
                <div className="grid gap-1">
                  <label className="text-xs font-medium text-muted-foreground">{wt("Description")}</label>
                  <Textarea
                    rows={2}
                    aria-label={wt("Description")}
                    placeholder={wt("FieldDescriptionPlaceholder")}
                    value={description}
                    onChange={(event) => setDescription(event.target.value)}
                    className="text-xs"
                  />
                </div>
              )}
            </div>

            <div className="flex items-center justify-end gap-1.5 border-t border-border-subtle px-4 py-2.5">
              <Button type="button" size="sm" variant="outline" onClick={() => setOpen(false)}>
                {wt("Cancel")}
              </Button>
              <Button
                type="button"
                size="sm"
                disabled={tools.busy || !clean || duplicate || (kind === "relation" && !relationTarget)}
                onClick={submit}
              >
                {wt("AddField")}
              </Button>
            </div>
          </div>
        </div>
      </PopoverContent>
    </Popover>
  );
}

export function FieldConfigPopover({
  table,
  view,
  tools,
  onAddField,
  onEditField,
}: {
  table: Table;
  view: View;
  tools: Tools;
  onAddField?: () => void;
  onEditField?: (fieldID: string) => void;
}) {
  const [open, setOpen] = useState(false);
  const [query, setQuery] = useState("");
  const hiddenCount = view.view.hidden.length;
  const totalCount = view.view.fieldOrder.length;
  const shownCount = Math.max(0, totalCount - hiddenCount);

  return (
    <Popover
      open={open}
      onOpenChange={(next) => {
        setOpen(next);
        if (!next) setQuery("");
      }}
    >
      <PopoverTrigger asChild>
        <Button
          variant="ghost"
          size="sm"
          disabled={tools.busy}
          aria-label={wt("FieldConfig")}
          title={wt("FieldConfig")}
          className={`h-7 gap-1.5 px-2 text-xs font-medium ${hiddenCount > 0 ? "bg-primary-soft/70 text-primary hover:bg-primary-soft" : "text-muted-foreground hover:text-foreground"}`}
        >
          <Columns3 className="size-3.5 shrink-0" aria-hidden />
          <span className="@max-[1120px]/table-bar:hidden">{wt("FieldConfig")}</span>
          {hiddenCount > 0 && <span className="text-[11px] font-semibold tabular-nums">{shownCount}/{totalCount}</span>}
        </Button>
      </PopoverTrigger>
      <PopoverContent
        aria-label={wt("FieldConfig")}
        align="end"
        className="w-76 max-h-[min(70vh,32rem)] overflow-y-auto p-2.5"
      >
        <div className="grid gap-2">
          <div className="flex items-center gap-1.5">
            <div className="relative flex min-w-0 flex-1 items-center">
              <Search aria-hidden className="pointer-events-none absolute left-2 size-3.5 text-muted-foreground" />
              <Input
                aria-label={wt("SearchFields")}
                placeholder={wt("SearchFields")}
                value={query}
                onChange={(event) => setQuery(event.target.value)}
                className="h-7 pl-7 text-xs"
              />
            </div>
            {hiddenCount > 0 && (
              <span data-fields-hidden-summary="" className="shrink-0 text-[11px] tabular-nums text-muted-foreground">
                {formatMessage(wt("FieldsHiddenCount"), { count: hiddenCount })}
              </span>
            )}
          </div>
          {hiddenCount > 0 && (
            <div className="flex items-center justify-end text-xs text-muted-foreground">
              <button
                type="button"
                disabled={tools.busy}
                onClick={() => tools.patchView({ hidden: [] }, view)}
                className="hover:text-foreground disabled:opacity-40"
              >
                {wt("ShowAllFields")}
              </button>
            </div>
          )}
          <ViewFieldVisibilityList
            table={table}
            order={view.view.fieldOrder}
            hidden={view.view.hidden}
            disabled={tools.busy}
            compact
            filterQuery={query}
            onEditField={
              onEditField
                ? (fieldID) => {
                    setOpen(false);
                    onEditField(fieldID);
                  }
                : undefined
            }
            onReorder={(fieldOrder) => tools.patchView({ fieldOrder }, view)}
            onToggleVisible={(hidden) => tools.patchView({ hidden }, view)}
            visibleLabel={(name) => `${viewText("Visible")} ${name}`}
            upLabel={(name) => `${viewText("Up")} ${name}`}
            downLabel={(name) => `${viewText("Down")} ${name}`}
          />
          {onAddField && (
            <div className="border-t border-border/60 pt-1.5">
              <Button
                type="button"
                variant="ghost"
                size="sm"
                disabled={tools.busy}
                onClick={() => {
                  setOpen(false);
                  onAddField();
                }}
                className="h-7 w-full justify-start gap-1.5 px-1.5 text-xs text-muted-foreground hover:text-foreground"
              >
                <Plus className="size-3.5" aria-hidden />
                {wt("NewField")}
              </Button>
            </div>
          )}
        </div>
      </PopoverContent>
    </Popover>
  );
}

export function ViewSettingsFields({
  table,
  view,
  tools,
  frozenFieldID,
  onFreezeUpTo,
  onUnfreezeAll,
  onPersistPresentation,
  showGanttRowMode = false,
}: {
  table: Table;
  view: View;
  tools: Tools;
  frozenFieldID?: string;
  onFreezeUpTo?: (fieldID: string) => void;
  onUnfreezeAll?: () => void;
  onPersistPresentation?: (patch: ViewPresentationPatch) => void;
  showGanttRowMode?: boolean;
}) {
  const layout = view.view.layout;

  const visibleOrderedFields = useMemo(
    () =>
      view.view.fieldOrder
        .filter((id) => !view.view.hidden.includes(id))
        .map((id) => table.fields.find((field) => field.id === id))
        .filter((field): field is FieldInfo => Boolean(field)),
    [table.fields, view.view.fieldOrder, view.view.hidden],
  );
  const selectFields = useMemo(
    () => table.fields.filter((field) => field.kind === "select" && !field.config.multiple),
    [table.fields],
  );
  const attachmentFields = useMemo(
    () => table.fields.filter((field) => field.kind === "attachment"),
    [table.fields],
  );
  const dateFields = useMemo(
    () => table.fields.filter((field) => ["date", "createdAt", "updatedAt"].includes(field.kind)),
    [table.fields],
  );

  if (layout === "plugin") return null;

  const fieldOptions = (items: readonly FieldInfo[], emptyLabel?: string): TableSelectOption[] => [
    ...(emptyLabel ? [{ value: "", label: emptyLabel }] : []),
    ...items.map((field) => ({
      value: field.id,
      label: field.name,
      icon: <FieldIcon kind={field.kind} className="size-3.5" />,
    })),
  ];

  return (
    <>
      {layout === "table" && onFreezeUpTo && onUnfreezeAll && (
        <div className="grid gap-1.5">
          <span className="text-xs font-medium text-muted-foreground">{viewText("FrozenColumn")}</span>
          <TableSelect
            aria-label={viewText("FrozenColumn")}
            value={frozenFieldID ?? ""}
            size="sm"
            disabled={tools.busy}
            options={fieldOptions(visibleOrderedFields, viewText("NoFrozenColumn"))}
            onChange={(selected) => {
              if (!selected) onUnfreezeAll();
              else onFreezeUpTo(selected);
            }}
          />
        </div>
      )}

      {layout === "board" && (
        <>
          <div className="grid gap-1.5">
            <span className="text-xs font-medium text-muted-foreground">{wt("GroupByField")}</span>
            <TableSelect
              aria-label={wt("GroupByField")}
              value={view.view.groupByFieldID ?? ""}
              size="sm"
              disabled={tools.busy || selectFields.length === 0}
              options={fieldOptions(selectFields)}
              onChange={(val) => tools.patchView({ groupByFieldID: val }, view)}
            />
          </div>
          <div className="grid gap-1.5">
            <span className="text-xs font-medium text-muted-foreground">{wt("CoverField")}</span>
            <TableSelect
              aria-label={wt("CoverField")}
              value={view.view.coverFieldID ?? ""}
              size="sm"
              disabled={tools.busy}
              options={fieldOptions(attachmentFields, wt("CoverFieldNone"))}
              onChange={(next) => {
                if (onPersistPresentation) onPersistPresentation({ coverFieldID: next || "" });
                else tools.patchView({ coverFieldID: next || null }, view);
              }}
            />
          </div>
        </>
      )}

      {layout === "calendar" && (
        <>
          <div className="grid gap-1.5">
            <span className="text-xs font-medium text-muted-foreground">{wt("StartDateField")}</span>
            <TableSelect
              aria-label={wt("StartDateField")}
              value={view.view.dateFieldID ?? ""}
              size="sm"
              disabled={tools.busy || dateFields.length === 0}
              options={fieldOptions(dateFields)}
              onChange={(val) => tools.patchView({ dateFieldID: val }, view)}
            />
          </div>
          <div className="grid gap-1.5">
            <span className="text-xs font-medium text-muted-foreground">{wt("EndDateField")}</span>
            <TableSelect
              aria-label={wt("EndDateField")}
              value={view.view.endDateFieldID ?? ""}
              size="sm"
              disabled={tools.busy}
              options={fieldOptions(dateFields, wt("EndDateFieldNone"))}
              onChange={(val) => tools.patchView({ endDateFieldID: val || null }, view)}
            />
          </div>
        </>
      )}

      {layout === "gantt" && (
        <>
          <div className="grid gap-1.5">
            <span className="text-xs font-medium text-muted-foreground">{wt("StartDateField")}</span>
            <TableSelect
              aria-label={wt("StartDateField")}
              value={view.view.dateFieldID ?? ""}
              size="sm"
              disabled={tools.busy || dateFields.length === 0}
              options={fieldOptions(dateFields)}
              onChange={(val) => tools.patchView({ dateFieldID: val }, view)}
            />
          </div>
          <div className="grid gap-1.5">
            <span className="text-xs font-medium text-muted-foreground">{wt("EndDateField")}</span>
            <TableSelect
              aria-label={wt("EndDateField")}
              value={view.view.endDateFieldID ?? ""}
              size="sm"
              disabled={tools.busy}
              options={fieldOptions(dateFields, wt("EndDateFieldNone"))}
              onChange={(val) => tools.patchView({ endDateFieldID: val || null }, view)}
            />
          </div>
          {selectFields.length > 0 && (
            <div className="grid gap-1.5">
              <span className="text-xs font-medium text-muted-foreground">{wt("GroupByField")}</span>
              <TableSelect
                aria-label={wt("GroupByField")}
                value={view.view.groupByFieldID ?? ""}
                size="sm"
                disabled={tools.busy}
                options={fieldOptions(selectFields, wt("GroupByFieldNone"))}
                onChange={(val) => tools.patchView({ groupByFieldID: val || null }, view)}
              />
            </div>
          )}
          {showGanttRowMode && (
            <div className="grid gap-1.5">
              <span className="text-xs font-medium text-muted-foreground">{wt("GanttRowMode")}</span>
              <div role="group" aria-label={wt("GanttRowMode")} className="grid grid-cols-2 rounded-control border bg-muted/30 p-0.5">
                {(["all_rows", "visible_horizon"] as const).map((modeOption) => {
                  const active = (view.view.ganttRowMode ?? "all_rows") === modeOption;
                  return (
                    <button
                      key={modeOption}
                      type="button"
                      aria-pressed={active}
                      disabled={tools.busy}
                      onClick={() => {
                        if (onPersistPresentation) onPersistPresentation({ ganttRowMode: modeOption });
                        else tools.patchView({ ganttRowMode: modeOption }, view);
                      }}
                      className={`h-6 rounded-[4px] px-2 text-xs font-medium transition-colors ${active ? "bg-background text-foreground shadow-xs" : "text-muted-foreground hover:text-foreground"}`}
                    >
                      {wt(modeOption === "all_rows" ? "GanttRowModeAll" : "GanttRowModeVisible")}
                    </button>
                  );
                })}
              </div>
            </div>
          )}
        </>
      )}

      {layout === "timeline" && (
        <div className="grid gap-1.5">
          <span className="text-xs font-medium text-muted-foreground">{wt("DateField")}</span>
          <TableSelect
            aria-label={wt("DateField")}
            value={view.view.dateFieldID ?? ""}
            size="sm"
            disabled={tools.busy}
            options={fieldOptions(dateFields, wt("DateFieldDefault"))}
            onChange={(val) => tools.patchView({ dateFieldID: val || null }, view)}
          />
        </div>
      )}
    </>
  );
}

export function LayoutEditor({
  table,
  view,
  tools,
}: {
  table: Table;
  view: View;
  tools: Tools;
}) {
  const existing = view.view,
    [order, reorder] = useState(existing.fieldOrder),
    [hidden, hide] = useState(existing.hidden);
  const next = {
    ...(!sameCell(existing.fieldOrder, order) && { fieldOrder: order }),
    ...(!sameCell(existing.hidden, hidden) && { hidden }),
  };
  const valid = Object.keys(next).length > 0;
  return (
    <ToolDialog
      title={`${wt("Fields")} · ${existing.name}`}
      close={tools.close}
      footer={
        <>
          <Button onClick={tools.close}>{wt("Cancel")}</Button>
          <Button disabled={!valid || tools.busy} onClick={() => tools.patchView(next)}>{wt("Apply")}</Button>
        </>
      }
    >
      <ProblemView problem={tools.write.state.problem} />
      {view.issues.map((issue) => (
        <p key={issue.fieldPath}>
          {issue.lastName} · {issue.fieldID} · {issue.fieldPath}: {issue.reason}
        </p>
      ))}
      <ViewFieldVisibilityList
        table={table}
        order={order}
        hidden={hidden}
        disabled={tools.busy}
        onReorder={reorder}
        onToggleVisible={hide}
        visibleLabel={name => `${wt("Visible")} · ${name}`}
        upLabel={() => wt("Up")}
        downLabel={() => wt("Down")}
        textButtons
      />
    </ToolDialog>
  );
}
