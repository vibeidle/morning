import { useEffect, useMemo, useRef, useState } from "react";
import {
  ArrowDown,
  ArrowUp,
  ArrowUpDown,
  ChevronDown,
  Columns3,
  GripVertical,
  ListFilter,
  MoreHorizontal,
  Plus,
  Search,
  SlidersHorizontal,
  Trash2,
  X,
} from "lucide-react";
import { Popover as PopoverPrimitive } from "radix-ui";
import { Button } from "@/components/ui/button";
import { Checkbox, Input, NativeSelect } from "@/components/ui/form";
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuRadioGroup, DropdownMenuRadioItem, DropdownMenuTrigger, Popover, PopoverContent, PopoverTrigger } from "@/components/ui/menu";
import { type Schemas } from "@/lib/api";
import { moveBefore, optionKind } from "@/lib/workspace-fields";
import { parseInput, sameCell, type FieldInfo, type Table, type View } from "@/lib/workspace-rows";
import { cellText } from "@/lib/workspace-values";
import { fieldTerm, shellText as viewText, wt, workspaceLocale } from "@/locales/workspace";
import { ToolDialog, type Tools } from "./definition";
import { ProblemView } from "./write";
import { OptionList } from "@/components/table/option-list";
import { OptionChip } from "@/components/table/editor-ui";
import { IdentityPicker, PageLinkPicker, RelationPicker } from "@/components/table/references";
import { FieldIcon } from "@/components/table/field-icon";
import type { ViewPresentationPatch } from "@/components/table/view-session";

type Filter = Schemas["http.TableFilterInput"];
const comparisonSigns: Record<string, string> = { eq: "=", isNot: "≠", lt: "<", lte: "≤", gt: ">", gte: "≥" };

function displayValue(field: FieldInfo | undefined, value: unknown): string {
  if (value == null) return "";
  if (field && optionKind(field.kind)) return field.config.options?.find(option => option.id === value)?.name ?? String(value);
  if (typeof value === "number") return new Intl.NumberFormat(workspaceLocale()).format(value);
  if (typeof value === "boolean") return viewText(value ? "true" : "false");
  return cellText(value);
}

function condition(table: Table, filter: Filter): string {
  if ("all" in filter) return viewText("AllRows");
  if ("args" in filter) return `${fieldTerm(filter.op)} (${filter.args.map(item => condition(table, item)).join(", ")})`;
  const field = table.fields.find(entry => entry.id === filter.field);
  const value = (operand: unknown) => displayValue(field, operand);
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
export function filterChips(table: Table, filter?: Filter) {
  const entries: { key: string; path: number[]; label: string }[] = [];
  function visit(current: Filter, path: number[] = []) {
    if ("args" in current) {
      if (current.op === "not" || current.op === "and" || current.op === "or") entries.push({ key: `group-${path.join(".")}`, path, label: condition(table, current) });
      if (current.op !== "not") current.args.forEach((child, index) => visit(child, [...path, index]));
    }
    else entries.push({ key: path.join("."), path, label: condition(table, current) });
  }
  if (filter) visit(filter);
  return entries;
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

function ChoiceMenu({ label, value, choices, change, className, compact = false }: {
  label: string; value: string; choices: { value: string; label: string }[]; change: (value: string) => void; className?: string; compact?: boolean;
}) {
  const selected = choices.find(choice => choice.value === value)?.label ?? "";
  return <DropdownMenu modal={false}>
    <DropdownMenuTrigger asChild><Button type="button" variant={compact ? "ghost" : "outline"} className={`justify-between ${compact ? "h-6 gap-1 px-1.5" : ""} ${className ?? ""}`} aria-label={label}>{selected || label}{compact && <ChevronDown className="size-3.5" />}</Button></DropdownMenuTrigger>
    <DropdownMenuContent aria-label={label} className="max-h-64 overflow-y-auto">
      <DropdownMenuRadioGroup value={value} onValueChange={change}>
        {choices.map(choice => <DropdownMenuRadioItem key={choice.value} value={choice.value}>{choice.label}</DropdownMenuRadioItem>)}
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
    <PopoverTrigger asChild><Button type="button" variant="outline" aria-label={label} className="min-w-36 justify-start">
      {selected.length ? <OptionChip field={field} id={selected[0]} /> : viewText("ChooseValue")}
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
}: {
  field: FieldInfo;
  op: string;
  value: unknown;
  change: (value: unknown) => void;
  label: string;
  inline?: boolean;
}) {
  if (optionKind(field.kind) && op !== "text.search") return inline ? <InlineOptionValue field={field} selected={typeof value === "string" ? [value] : []} change={change} /> : <OptionValue field={field} value={value} change={change} label={label} />;
  if (field.kind === "relation") return <RelationOperand field={field} value={value} change={change} label={label} inline={inline} />;
  if (field.kind === "identity") return <IdentityOperand field={field} value={value} change={change} label={label} inline={inline} />;
  if (field.kind === "file" && inline) return <PageLinkPicker selected={typeof value === "string" ? value : undefined} choose={caption => change(caption.id)} />;
  if (field.kind === "file") return <Popover>
    <PopoverTrigger asChild><Button type="button" variant="outline" aria-label={label} className="justify-start">{typeof value === "string" ? value : viewText("ChooseValue")}</Button></PopoverTrigger>
    <PopoverContent aria-label={label}><PageLinkPicker selected={typeof value === "string" ? value : undefined} choose={caption => change(caption.id)} /></PopoverContent>
  </Popover>;
  if (field.kind === "checkbox") return <label className="flex items-center gap-2 rounded-control border px-2 py-1.5 text-sm">
    <Checkbox aria-label={label} checked={value === true} onCheckedChange={checked => change(checked === true)} />
    {viewText(value === true ? "true" : "false")}
  </label>;
  return (
    <Input
      type={field.kind === "number" ? "number" : field.kind === "date" ? field.config.withTime ? "datetime-local" : "date" : "text"}
      step={field.kind === "number" ? "any" : undefined}
      aria-label={label}
      value={value instanceof OperandText ? value.text : cellText(value)}
      onChange={(event) => change(new OperandText(event.target.value))}
    />
  );
}

function RelationOperand({ field, value, change, label, inline }: { field: FieldInfo; value: unknown; change: (value: unknown) => void; label: string; inline: boolean }) {
  const inputRef = useRef<HTMLInputElement>(null), [query, search] = useState("");
  const picker = <RelationPicker field={field} query={query} selected={typeof value === "string" ? [value] : []} inputRef={inputRef}
    search={search} choose={caption => change(caption.id)} removeLast={() => change(undefined)} commit={() => {}} />;
  if (inline) return picker;
  return <Popover>
    <PopoverTrigger asChild><Button type="button" variant="outline" aria-label={label} className="justify-start">{typeof value === "string" ? value : viewText("ChooseValue")}</Button></PopoverTrigger>
    <PopoverContent aria-label={label}>{picker}</PopoverContent>
  </Popover>;
}

function IdentityOperand({ field, value, change, label, inline }: { field: FieldInfo; value: unknown; change: (value: unknown) => void; label: string; inline: boolean }) {
  const inputRef = useRef<HTMLInputElement>(null), [query, search] = useState("");
  const picker = <IdentityPicker field={field} query={query} selected={typeof value === "string" ? [value] : []} inputRef={inputRef}
    search={search} choose={caption => change(caption.id)} removeLast={() => change(undefined)} commit={() => {}} />;
  if (inline) return picker;
  return <Popover>
    <PopoverTrigger asChild><Button type="button" variant="outline" aria-label={label} className="justify-start">{typeof value === "string" ? value : viewText("ChooseValue")}</Button></PopoverTrigger>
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
function Condition({
  table,
  view,
  draft,
  change,
  remove,
  depth = 0,
  compact = false,
  inlineValues = false,
}: {
  table: Table;
  view: View;
  draft: Draft;
  change: (next: Draft) => void;
  remove: () => void;
  depth?: number;
  compact?: boolean;
  inlineValues?: boolean;
}) {
  const field = table.fields.find((entry) => entry.id === draft.field),
    op = draft.op ?? "";
  const operators = field?.operators.filter(operator => operator !== "text.search" || field.fullTextSelected) ?? [];
  const changeOperator = (value: string) => { if (field) change({ field: field.id, op: value }); };
  const showHeaderControls = !compact && (depth > 0 || Boolean(draft.field) || Boolean(draft.args));
  return (
    <fieldset className={`grid min-w-0 ${compact ? "" : showHeaderControls ? "gap-1.5 rounded-control border border-border/70 p-2" : "gap-1.5"}`}>
      {showHeaderControls && <div className="flex flex-wrap items-center gap-1">
        {draft.args && <ChoiceMenu label={viewText("Group")} value={op} choices={["and", "or"].map(value => ({ value, label: fieldTerm(value) }))} change={value => change({ ...draft, op: value })} />}
        {depth === 0 && <Button type="button" size="sm" variant={op === "not" ? "secondary" : "ghost"} className="h-7 px-2 text-xs" aria-label={fieldTerm("not")} aria-pressed={op === "not"} onClick={() => change(op === "not" && draft.args?.length === 1 ? draft.args[0] : { op: "not", args: [draft] })}>{fieldTerm("not")}</Button>}
        <Button type="button" variant="ghost" size="sm" className="ml-auto h-7 px-2 text-xs text-muted-foreground hover:text-destructive" onClick={remove}>{viewText("Remove")}</Button>
      </div>}
      {draft.args ? (
        <>
          {draft.args.map((child, index) => (
            <Condition
              key={`${index}:${child.field}:${child.op}`}
              table={table}
              view={view}
              draft={child}
              depth={depth + 1}
              inlineValues={inlineValues}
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
            <Button type="button" variant="ghost" size="sm" className="h-7 justify-start px-2 text-xs text-muted-foreground" onClick={() => change({ ...draft, args: [...draft.args!, {}] })}>
              {viewText("Add")} {viewText("Condition")}
            </Button>
          )}
        </>
      ) : (
        <>
          {compact && field ? <div className="flex min-w-0 items-center gap-1.5 px-1 pt-0.5 pb-2 text-sm text-muted-foreground">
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
          </div> : <ChoiceMenu label={viewText("Field")} value={draft.field ?? ""} choices={[
            ...(!field && draft.field ? [{ value: draft.field, label: `${draft.field} · ${viewText("MissingField")}` }] : []),
            ...table.fields.map(item => ({ value: item.id, label: `${item.name}${view.view.hidden.includes(item.id) ? ` · ${viewText("Hidden")}` : ""}` })),
          ]} change={value => change({ field: value })} />}
          {field && (
            <>
              {!compact && <ChoiceMenu label={viewText("Operator")} value={op} choices={operators.map(operator => ({ value: operator, label: fieldTerm(operator) }))} change={changeOperator} />}
              {op &&
                !presence.includes(op) &&
                (lists.includes(op) && inlineValues && optionKind(field.kind) ? <InlineOptionValue field={field} selected={(draft.values ?? []).filter((value): value is string => typeof value === "string")} multiple change={value => {
                  const values = draft.values ?? [];
                  change({ ...draft, values: values.includes(value) ? values.filter(item => item !== value) : [...values, value] });
                }} /> : lists.includes(op) ? (
                  <>
                    {(draft.values ?? []).map((value, index) => (
                      <div key={index}>
                        <Operand
                          field={field}
                          op={op}
                          value={value}
                          label={`${viewText("Value")} ${index + 1}`}
                          inline={inlineValues}
                          change={(value) =>
                            change({
                              ...draft,
                              values: draft.values!.map((old, at) => (at === index ? value : old)),
                            })
                          }
                        />
                        <Button
                          type="button"
                          variant="ghost"
                          size="sm"
                          className="h-7 px-2 text-xs text-muted-foreground hover:text-destructive"
                          onClick={() =>
                            change({ ...draft, values: draft.values!.filter((_, at) => at !== index) })
                          }
                        >
                          {viewText("Remove")}
                        </Button>
                      </div>
                    ))}
                    <Button
                      type="button"
                      variant="ghost"
                      size="sm"
                      className="h-7 justify-start px-2 text-xs text-muted-foreground"
                      onClick={() => change({ ...draft, values: [...(draft.values ?? []), undefined] })}
                    >
                      {viewText("Add")} {viewText("Value")}
                    </Button>
                  </>
                ) : (
                  (op === "range" ? (["start", "end"] as const) : (["value"] as const)).map((part) => (
                    <Operand
                      key={`${field.id}:${op}:${part}`}
                      field={field}
                      op={op}
                      value={draft[part]}
                      label={viewText(part === "start" ? "Start" : part === "end" ? "End" : "Value")}
                      inline={inlineValues}
                      change={(value) => change({ ...draft, [part]: value })}
                    />
                  ))
                ))}
            </>
          )}
        </>
      )}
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
function addFilter(filter: Filter | undefined, addition: Filter): Filter {
  if (!filter) return addition;
  if ("args" in filter && (filter.op === "and" || filter.op === "or")) return { ...filter, args: [...filter.args, addition] };
  return { op: "and", args: [filter, addition] };
}
export function FilterToolbar({ table, view, tools, request, onRequestHandled }: { table: Table; view: View; tools: Tools; request?: { field?: string; anchor?: HTMLElement }; onRequestHandled?: () => void }) {
  const [open, setOpen] = useState(false), [draft, setDraft] = useState<Draft>(), [group, setGroup] = useState(false);
  const [anchor, setAnchor] = useState<HTMLElement>();
  const baseFilter = useRef<Filter | null | undefined>(undefined), currentFilter = useRef(view.view.filter), apply = useRef(tools.patchView);
  currentFilter.current = view.view.filter;
  apply.current = tools.patchView;
  useEffect(() => {
    if (!request) return;
    baseFilter.current = view.view.filter ?? undefined;
    setGroup(false);
    setDraft(request.field ? { field: request.field } : {});
    setAnchor(request.anchor);
    setOpen(true);
    onRequestHandled?.();
  }, [request]);
  useEffect(() => {
    if (!open || !draft || tools.busy || !validFilter(draft, table)) return;
    const next = addFilter(baseFilter.current ?? undefined, filterInput(draft, table) as Filter);
    if (sameCell(next, currentFilter.current)) return;
    const timer = window.setTimeout(() => apply.current({ filter: next }), 200);
    return () => window.clearTimeout(timer);
  }, [draft, open, table, tools.busy]);
  function addGroup() {
    baseFilter.current = view.view.filter ?? undefined;
    setGroup(true);
    setDraft({ op: "and", args: [{}, {}] });
  }
  const activeCount = filterChips(table, view.view.filter).length;
  return <Popover open={open} onOpenChange={value => {
    setOpen(value);
    if (value) {
      if (!draft) {
        baseFilter.current = view.view.filter ?? undefined;
        setGroup(false);
        setDraft({});
      }
    } else {
      setDraft(undefined);
      setGroup(false);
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
        <span className="@max-[760px]/row-peek:hidden">{viewText("Filter")}</span>
        {activeCount > 0 && <span className="text-[11px] font-semibold tabular-nums">{activeCount}</span>}
      </Button>
    </PopoverTrigger>
    <PopoverContent aria-label={viewText("Filter")} align="start" className="max-h-[min(70vh,32rem)] w-[300px] overflow-y-auto p-2.5" onCloseAutoFocus={event => { if (anchor) { event.preventDefault(); anchor.focus({ preventScroll: true }); } }}>
      <div className="grid gap-2">
        <div className="flex items-center justify-between gap-2 pb-1 border-b border-border/60">
          <span className="text-xs font-semibold text-foreground">{viewText("Filter")}</span>
          {view.view.filter && (
            <button
              type="button"
              disabled={tools.busy}
              onClick={() => {
                tools.patchView({ filter: null });
                setDraft({});
                setGroup(false);
                baseFilter.current = undefined;
              }}
              className="text-xs text-muted-foreground hover:text-destructive"
            >
              {wt("ClearAll")}
            </button>
          )}
        </div>
        {group && <p className="text-xs text-muted-foreground">{viewText("FilterGroupHint")}</p>}
        <Condition
          table={table}
          view={view}
          draft={draft ?? {}}
          change={setDraft}
          remove={() => { setDraft({}); setGroup(false); }}
        />
        <div className="flex items-center justify-between gap-1 border-t border-border/60 pt-1.5">
          {!group ? (
            <Button type="button" variant="ghost" size="sm" className="h-7 gap-1 px-2 text-xs text-muted-foreground" onClick={addGroup}>
              <Plus className="size-3.5" aria-hidden />
              {viewText("AddFilterGroup")}
            </Button>
          ) : (
            <Button type="button" variant="ghost" size="sm" className="h-7 px-2 text-xs text-muted-foreground" onClick={() => { setGroup(false); setDraft({}); }}>
              {viewText("AddFilter")}
            </Button>
          )}
          <Button type="button" variant="ghost" size="sm" className="h-7 px-2 text-xs text-muted-foreground" onClick={() => { setOpen(false); setDraft(undefined); setGroup(false); }}>
            {viewText("Close")}
          </Button>
        </div>
      </div>
    </PopoverContent>
  </Popover>;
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
        <span className="@max-[760px]/row-peek:hidden">{viewText("Sort")}</span>
        {sort.length > 0 && <span className="text-[11px] font-semibold tabular-nums">{sort.length}</span>}
      </Button>
    </PopoverTrigger>
    <PopoverContent align="start" className="w-76 max-w-[calc(100vw-1rem)] max-h-[min(70vh,32rem)] overflow-y-auto p-2.5">
      <div className="grid gap-2">
        <div className="flex items-center justify-between gap-2 pb-1 border-b border-border/60">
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
          const fieldName = table.fields.find(field => field.id === item.field)?.name ?? item.field;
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
              <span className="min-w-0 flex-1 truncate text-xs font-medium">{fieldName}</span>
              <Button
                size="sm"
                variant="ghost"
                className="h-6 shrink-0 gap-1 px-1.5 text-xs text-muted-foreground hover:text-foreground"
                aria-label={viewText(item.desc ? "AscendingDirection" : "DescendingDirection")}
                disabled={tools.busy}
                onClick={() => update(sort.map(entry => entry.field === item.field ? { ...entry, desc: !item.desc } : entry))}
              >
                {item.desc ? <ArrowDown className="size-3" /> : <ArrowUp className="size-3" />}
                <span>{viewText(item.desc ? "DescendingDirection" : "AscendingDirection")}</span>
              </Button>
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
        <NativeSelect
          aria-label={viewText("AddSort")}
          disabled={tools.busy || !available.length}
          value=""
          onChange={event => update([...sort, { field: event.target.value }])}
          className="h-7 text-xs"
        >
          <option value="" disabled>{viewText("AddSort")}</option>
          {available.map(field => <option key={field.id} value={field.id}>{field.name}</option>)}
        </NativeSelect>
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
            className="flex items-center gap-2 rounded-control px-1.5 py-1 hover:bg-muted focus-visible:ring-2 focus-visible:ring-ring"
          >
            <GripVertical aria-hidden="true" className="size-3.5 shrink-0 cursor-grab text-muted-foreground/70" />
            <Checkbox
              aria-label={visibleLabel(field.name)}
              checked={!hidden.includes(id)}
              disabled={disabled}
              onCheckedChange={checked => toggle(id, checked === true)}
            />
            <span className="min-w-0 flex-1 truncate text-sm">
              <FieldIcon className="mr-1.5 inline-block size-3.5 text-faint" kind={field.kind} />
              {field.name}
            </span>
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

export function FieldConfigPopover({
  table,
  view,
  tools,
  onAddField,
}: {
  table: Table;
  view: View;
  tools: Tools;
  onAddField?: () => void;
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
          <span className="@max-[760px]/row-peek:hidden">{wt("FieldConfig")}</span>
          {hiddenCount > 0 && <span className="text-[11px] font-semibold tabular-nums">{shownCount}/{totalCount}</span>}
        </Button>
      </PopoverTrigger>
      <PopoverContent
        aria-label={wt("FieldConfig")}
        align="start"
        className="w-72 max-h-[min(70vh,32rem)] overflow-y-auto p-2.5"
      >
        <div className="grid gap-2">
          <div className="relative flex items-center">
            <Search aria-hidden className="pointer-events-none absolute left-2 size-3.5 text-muted-foreground" />
            <Input
              aria-label={wt("SearchFields")}
              placeholder={wt("SearchFields")}
              value={query}
              onChange={(event) => setQuery(event.target.value)}
              className="h-7 pl-7 text-xs"
            />
          </div>
          <div className="flex items-center justify-between gap-2 text-xs text-muted-foreground">
            <span>{wt("FieldConfig")}</span>
            <div className="flex items-center gap-2">
              <button
                type="button"
                disabled={tools.busy || hiddenCount === 0}
                onClick={() => tools.patchView({ hidden: [] }, view)}
                className="hover:text-foreground disabled:opacity-40"
              >
                {wt("ShowAllFields")}
              </button>
              <button
                type="button"
                disabled={tools.busy || shownCount <= 1}
                onClick={() => {
                  const keep = table.primary ?? view.view.fieldOrder[0];
                  const nextHidden = view.view.fieldOrder.filter((id) => id !== keep);
                  tools.patchView({ hidden: nextHidden }, view);
                }}
                className="hover:text-foreground disabled:opacity-40"
              >
                {wt("HideAllFields")}
              </button>
            </div>
          </div>
          <ViewFieldVisibilityList
            table={table}
            order={view.view.fieldOrder}
            hidden={view.view.hidden}
            disabled={tools.busy}
            compact
            filterQuery={query}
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

export function ViewConfigPopover({
  table,
  view,
  tools,
  frozenFieldID,
  onFreezeUpTo,
  onUnfreezeAll,
  onPersistPresentation,
}: {
  table: Table;
  view: View;
  tools: Tools;
  frozenFieldID?: string;
  onFreezeUpTo?: (fieldID: string) => void;
  onUnfreezeAll?: () => void;
  onPersistPresentation?: (patch: ViewPresentationPatch) => void;
}) {
  const [open, setOpen] = useState(false);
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

  return (
    <Popover open={open} onOpenChange={setOpen}>
      <PopoverTrigger asChild>
        <Button
          variant="ghost"
          size="sm"
          disabled={tools.busy}
          aria-label={wt("ViewConfig")}
          title={wt("ViewConfig")}
          className="h-7 gap-1.5 px-2 text-xs font-medium text-muted-foreground hover:text-foreground"
        >
          <SlidersHorizontal className="size-3.5 shrink-0" aria-hidden />
          <span className="@max-[760px]/row-peek:hidden">{wt("ViewConfig")}</span>
        </Button>
      </PopoverTrigger>
      <PopoverContent aria-label={wt("ViewConfig")} align="start" className="w-72 p-3">
        <div className="grid gap-3">
          <div className="border-b border-border/60 pb-1.5 text-xs font-semibold text-foreground">
            {wt("ViewConfig")}
          </div>

          {layout === "table" && onFreezeUpTo && onUnfreezeAll && (
            <label className="grid gap-1 text-xs font-medium text-muted-foreground">
              {viewText("FrozenColumn")}
              <NativeSelect
                aria-label={viewText("FrozenColumn")}
                value={frozenFieldID ?? ""}
                disabled={tools.busy}
                onChange={(event) => {
                  const selected = event.target.value;
                  if (!selected) onUnfreezeAll();
                  else onFreezeUpTo(selected);
                }}
                className="h-7 text-xs"
              >
                <option value="">{viewText("NoFrozenColumn")}</option>
                {visibleOrderedFields.map((field) => (
                  <option key={field.id} value={field.id}>
                    {field.name}
                  </option>
                ))}
              </NativeSelect>
            </label>
          )}

          {layout === "board" && (
            <>
              <label className="grid gap-1 text-xs font-medium text-muted-foreground">
                {wt("GroupByField")}
                <NativeSelect
                  aria-label={wt("GroupByField")}
                  value={view.view.groupByFieldID ?? ""}
                  disabled={tools.busy || selectFields.length === 0}
                  onChange={(event) => tools.patchView({ groupByFieldID: event.target.value }, view)}
                  className="h-7 text-xs"
                >
                  {selectFields.map((field) => (
                    <option key={field.id} value={field.id}>
                      {field.name}
                    </option>
                  ))}
                </NativeSelect>
              </label>
              <label className="grid gap-1 text-xs font-medium text-muted-foreground">
                {wt("CoverField")}
                <NativeSelect
                  aria-label={wt("CoverField")}
                  value={view.view.coverFieldID ?? ""}
                  disabled={tools.busy}
                  onChange={(event) => {
                    const next = event.target.value;
                    if (onPersistPresentation) onPersistPresentation({ coverFieldID: next || "" });
                    else tools.patchView({ coverFieldID: next || null }, view);
                  }}
                  className="h-7 text-xs"
                >
                  <option value="">{wt("CoverFieldNone")}</option>
                  {attachmentFields.map((field) => (
                    <option key={field.id} value={field.id}>
                      {field.name}
                    </option>
                  ))}
                </NativeSelect>
              </label>
            </>
          )}

          {layout === "calendar" && (
            <>
              <label className="grid gap-1 text-xs font-medium text-muted-foreground">
                {wt("StartDateField")}
                <NativeSelect
                  aria-label={wt("StartDateField")}
                  value={view.view.dateFieldID ?? ""}
                  disabled={tools.busy || dateFields.length === 0}
                  onChange={(event) => tools.patchView({ dateFieldID: event.target.value }, view)}
                  className="h-7 text-xs"
                >
                  {dateFields.map((field) => (
                    <option key={field.id} value={field.id}>
                      {field.name}
                    </option>
                  ))}
                </NativeSelect>
              </label>
              <label className="grid gap-1 text-xs font-medium text-muted-foreground">
                {wt("EndDateField")}
                <NativeSelect
                  aria-label={wt("EndDateField")}
                  value={view.view.endDateFieldID ?? ""}
                  disabled={tools.busy}
                  onChange={(event) => tools.patchView({ endDateFieldID: event.target.value || null }, view)}
                  className="h-7 text-xs"
                >
                  <option value="">{wt("EndDateFieldNone")}</option>
                  {dateFields.map((field) => (
                    <option key={field.id} value={field.id}>
                      {field.name}
                    </option>
                  ))}
                </NativeSelect>
              </label>
            </>
          )}

          {layout === "gantt" && (
            <>
              <label className="grid gap-1 text-xs font-medium text-muted-foreground">
                {wt("StartDateField")}
                <NativeSelect
                  aria-label={wt("StartDateField")}
                  value={view.view.dateFieldID ?? ""}
                  disabled={tools.busy || dateFields.length === 0}
                  onChange={(event) => tools.patchView({ dateFieldID: event.target.value }, view)}
                  className="h-7 text-xs"
                >
                  {dateFields.map((field) => (
                    <option key={field.id} value={field.id}>
                      {field.name}
                    </option>
                  ))}
                </NativeSelect>
              </label>
              <label className="grid gap-1 text-xs font-medium text-muted-foreground">
                {wt("EndDateField")}
                <NativeSelect
                  aria-label={wt("EndDateField")}
                  value={view.view.endDateFieldID ?? ""}
                  disabled={tools.busy}
                  onChange={(event) => tools.patchView({ endDateFieldID: event.target.value || null }, view)}
                  className="h-7 text-xs"
                >
                  <option value="">{wt("EndDateFieldNone")}</option>
                  {dateFields.map((field) => (
                    <option key={field.id} value={field.id}>
                      {field.name}
                    </option>
                  ))}
                </NativeSelect>
              </label>
              {selectFields.length > 0 && (
                <label className="grid gap-1 text-xs font-medium text-muted-foreground">
                  {wt("GroupByField")}
                  <NativeSelect
                    aria-label={wt("GroupByField")}
                    value={view.view.groupByFieldID ?? ""}
                    disabled={tools.busy}
                    onChange={(event) => tools.patchView({ groupByFieldID: event.target.value || null }, view)}
                    className="h-7 text-xs"
                  >
                    <option value="">{wt("GroupByFieldNone")}</option>
                    {selectFields.map((field) => (
                      <option key={field.id} value={field.id}>
                        {field.name}
                      </option>
                    ))}
                  </NativeSelect>
                </label>
              )}
              <label className="grid gap-1 text-xs font-medium text-muted-foreground">
                {wt("GanttRowMode")}
                <NativeSelect
                  aria-label={wt("GanttRowMode")}
                  value={view.view.ganttRowMode ?? "all_rows"}
                  disabled={tools.busy}
                  onChange={(event) => {
                    const nextMode = event.target.value as "all_rows" | "visible_horizon";
                    if (onPersistPresentation) onPersistPresentation({ ganttRowMode: nextMode });
                    else tools.patchView({ ganttRowMode: nextMode }, view);
                  }}
                  className="h-7 text-xs"
                >
                  <option value="all_rows">{wt("GanttRowModeAll")}</option>
                  <option value="visible_horizon">{wt("GanttRowModeVisible")}</option>
                </NativeSelect>
              </label>
            </>
          )}

          {layout === "timeline" && (
            <label className="grid gap-1 text-xs font-medium text-muted-foreground">
              {wt("DateField")}
              <NativeSelect
                aria-label={wt("DateField")}
                value={view.view.dateFieldID ?? ""}
                disabled={tools.busy}
                onChange={(event) => tools.patchView({ dateFieldID: event.target.value || null }, view)}
                className="h-7 text-xs"
              >
                <option value="">{wt("DateFieldDefault")}</option>
                {dateFields.map((field) => (
                  <option key={field.id} value={field.id}>
                    {field.name}
                  </option>
                ))}
              </NativeSelect>
            </label>
          )}
        </div>
      </PopoverContent>
    </Popover>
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
