import { useId, useLayoutEffect, useRef, useState, type KeyboardEvent, type ReactNode, type Ref } from "react";
import { Check, GripVertical, MoreHorizontal } from "lucide-react";
import { Input } from "@/components/ui/form";
import { Popover, PopoverAnchor, PopoverContent, PopoverTrigger } from "@/components/ui/menu";
import { formatMessage } from "@/locales/format-message";
import { tableText as wt } from "@/locales/workspace";
import type { FieldInfo } from "@/lib/workspace-rows";
import { completeOptions, optionRange } from "@/lib/workspace-fields";
import { OptionChip } from "./editor-ui";

type Option = NonNullable<FieldInfo["config"]["options"]>[number];
type Props = {
  field: FieldInfo;
  selected: string[];
  query: string;
  search: (query: string) => void;
  choose: (id: string) => void;
  inputRef?: Ref<HTMLInputElement>;
  selectedChips?: ReactNode;
  create?: (name: string) => void;
  refresh?: () => void;
  optionEditor?: (option: Option) => ReactNode;
  reorder?: (id: string, before: string | null) => void;
  removeLast?: () => void;
  multiple?: boolean;
  tab?: (backward: boolean) => void;
  keyDown?: (event: KeyboardEvent<HTMLInputElement>) => boolean;
  leadingCheck?: boolean;
};

const pageSize = 50;
const optionMenuWidth = 240;
const optionMenuOverlap = 26;

export function OptionList({ field, selected, query, search, choose, inputRef, selectedChips, create, refresh, optionEditor, reorder: reorderOption, removeLast, multiple, tab, keyDown, leadingCheck }: Props) {
  const listID = useId();
  const list = useRef<HTMLDivElement>(null);
  const editAnchor = useRef<HTMLElement | null>(null);
  const scrollHighlight = useRef(false);
  const dragging = useRef<string | undefined>(undefined);
  const [highlight, setHighlight] = useState(0), [limit, setLimit] = useState(pageSize);
  const [editing, setEditing] = useState<{ id: string; side: "left" | "right" }>();
  const editingID = editing?.id;
  const cellEditor = !!create;
  const options = field.config.options ?? [];
  const term = query.trim().toLocaleLowerCase();
  const matches = options.filter(option => option.name.toLocaleLowerCase().includes(term));
  const shown = matches.slice(0, limit);
  const complete = completeOptions(field);
  const reorder = complete ? reorderOption : undefined;
  const newName = complete && create && term && !matches.some(option => option.name.toLocaleLowerCase() === term) ? query.trim() : "";
  const active = Math.max(0, Math.min(highlight, matches.length + Number(!!newName) - 1));
  const optionID = (index: number) => `${listID}-${index}`;
  const activeID = active < shown.length || (newName && active === matches.length) ? optionID(active) : undefined;
  const searchLabel = wt(create ? "SearchOrCreateOption" : "SearchOptions");

  useLayoutEffect(() => {
    if (!scrollHighlight.current) return;
    scrollHighlight.current = false;
    const option = list.current?.ownerDocument.getElementById(optionID(active));
    if (option && list.current?.contains(option)) option.scrollIntoView?.({ block: "nearest" });
  }, [active, limit, listID]);

  function select(index: number) {
    if (matches[index]) choose(matches[index].id);
    else if (newName) create?.(newName);
    setHighlight(0);
  }
  function drop(before: string | null) {
    const id = dragging.current;
    if (id && id !== before) reorder?.(id, before);
    dragging.current = undefined;
  }
  return <>
    <div className={leadingCheck ? "peer mb-1.5" : `flex flex-wrap items-center gap-1 ${cellEditor ? "min-h-9 border-b bg-sidebar px-2 py-1.5" : "mb-2 min-h-8 rounded-control border px-2 py-1 focus-within:ring-2 focus-within:ring-ring"}`}>
      {selectedChips}
      <Input ref={inputRef} aria-label={searchLabel} aria-controls={listID} aria-activedescendant={activeID} placeholder={cellEditor && selected.length > 0 ? undefined : searchLabel} value={query} onChange={event => {
        search(event.target.value);
        setEditing(undefined);
        setLimit(pageSize);
        setHighlight(0);
        if (list.current) list.current.scrollTop = 0;
      }} onKeyDown={event => {
        if (keyDown?.(event) || event.nativeEvent.isComposing) return;
        if (event.key === "ArrowDown" || event.key === "ArrowUp") {
          event.preventDefault();
          const next = Math.max(0, Math.min(matches.length + Number(!!newName) - 1, active + (event.key === "ArrowDown" ? 1 : -1)));
          if (next !== active) scrollHighlight.current = true;
          setHighlight(next);
          if (next < matches.length && next >= limit) setLimit(limit + pageSize);
        } else if (event.key === "Enter") {
          event.preventDefault();
          select(active);
        } else if (event.key === "Backspace" && !query && removeLast) {
          event.preventDefault();
          removeLast();
        } else if (event.key === "Tab" && tab) {
          event.preventDefault();
          tab(event.shiftKey);
        }
      }} className={leadingCheck ? "block h-[30px] px-2 py-0" : `h-6 min-w-24 flex-1 bg-transparent p-0 focus:inset-ring-0 focus:ring-0 ${cellEditor ? "text-sm" : ""}`} />
    </div>
    {create && complete && <p className="px-3 pt-3 pb-1 text-xs text-muted-foreground">{wt("SelectOptionHint")}</p>}
    {!complete && field.optionsPage && <p role="status" className="px-2 pb-1 text-xs text-muted-foreground">{optionRange(field.optionsPage, options.length)} {wt("PartialOptions")} {refresh && <button type="button" className="underline" onClick={refresh}>{wt("More")}</button>}</p>}
    <div ref={list} id={listID} role="listbox" aria-label={field.name} aria-multiselectable={multiple || undefined} className={`overflow-y-auto ${cellEditor ? "max-h-[300px] px-1.5 pb-1.5" : "max-h-64"} ${leadingCheck ? "peer-focus-within:[&_[data-active]]:bg-accent" : ""}`}>
      {shown.map((option, index) => <div key={option.id} id={optionID(index)} role="option" aria-selected={selected.includes(option.id)}
        data-active={leadingCheck && active === index ? "" : undefined}
        className={`group/option flex items-center gap-1 rounded-control ${leadingCheck ? "h-[30px] px-2 hover:bg-hover focus-within:bg-hover" : cellEditor ? `h-[30px] px-1.5 ${editingID === option.id || active === index && editingID === undefined ? "bg-hover" : ""}` : `px-1 py-1 ${active === index ? "bg-accent" : ""}`}`}
        draggable={!!reorder} onDragStart={reorder && (() => { dragging.current = option.id; })}
        onDragEnd={reorder && (() => { dragging.current = undefined; })} onDragOver={reorder && (event => event.preventDefault())}
        onDrop={reorder && (event => { event.preventDefault(); drop(option.id); })}>
        {reorder && <GripVertical aria-hidden="true" className="size-3 shrink-0 cursor-grab text-muted-foreground opacity-0 group-hover/option:opacity-100 group-focus-within/option:opacity-100" />}
        <button type="button" className="flex min-w-0 flex-1 items-center gap-2 rounded-control text-left focus-visible:ring-2 focus-visible:ring-ring" onMouseEnter={() => setHighlight(index)} onClick={() => select(index)}>
          {leadingCheck && <span aria-hidden="true" className={`flex size-3.5 shrink-0 items-center justify-center rounded-[3px] border ${selected.includes(option.id) ? "border-primary bg-primary text-primary-foreground" : "border-input bg-background"}`}>{selected.includes(option.id) && <Check className="size-3" />}</span>}
          <OptionChip field={field} id={option.id} />
          {!cellEditor && !leadingCheck && selected.includes(option.id) && <Check aria-hidden="true" className="ml-auto size-4 shrink-0" />}
        </button>
        {optionEditor && <Popover open={editingID === option.id} onOpenChange={open => {
          const anchor = editAnchor.current;
          if (!open || !anchor) { setEditing(undefined); return; }
          const fitsRight = anchor.getBoundingClientRect().right + optionMenuWidth - optionMenuOverlap + 8 <= anchor.ownerDocument.documentElement.clientWidth;
          setEditing({ id: option.id, side: fitsRight ? "right" : "left" });
        }}>
          {editingID === option.id && <PopoverAnchor virtualRef={editAnchor} />}
          <PopoverTrigger asChild><button type="button" aria-label={`${wt("OptionActions")} ${option.name}`} onClick={event => { editAnchor.current = event.currentTarget.parentElement; }} className="rounded-control p-1 text-muted-foreground opacity-0 hover:bg-muted group-hover/option:opacity-100 group-focus-within/option:opacity-100 data-[state=open]:opacity-100"><MoreHorizontal aria-hidden className="size-4" /></button></PopoverTrigger>
          <PopoverContent side={editing?.side} align="start" sideOffset={editing?.side === "left" ? 4 : -optionMenuOverlap} alignOffset={-5} collisionPadding={8} aria-label={`${wt("OptionActions")} ${option.name}`} style={{ width: optionMenuWidth }} className="max-h-(--radix-popover-content-available-height) overflow-auto p-1.5" onOpenAutoFocus={event => event.preventDefault()}>{optionEditor(option)}</PopoverContent>
        </Popover>}
      </div>)}
      {newName && <button type="button" id={optionID(matches.length)} role="option" aria-label={formatMessage(wt("CreateNamedOption"), { name: newName })} aria-selected={active === matches.length} className={`flex h-[30px] w-full items-center gap-2 rounded-control pl-7 text-left text-sm ${active === matches.length ? "bg-hover" : ""}`} onMouseEnter={() => setHighlight(matches.length)} onClick={() => select(matches.length)}>
        <span className="text-muted-foreground">{wt("CreateOption")}</span><span className="rounded-chip bg-option-4-bg px-1.5 py-0.5 text-option-4-fg">{newName}</span>
      </button>}
      {!shown.length && !newName && <p className="px-2 py-3 text-sm text-muted-foreground">{wt("NoOptionMatches")}</p>}
      {reorder && matches.length > shown.length && <div aria-hidden="true" onDragOver={event => event.preventDefault()} onDrop={event => { event.preventDefault(); drop(null); }} className="h-2" />}
    </div>
    {matches.length > shown.length && <button type="button" className="mt-1 w-full rounded-control px-2 py-1 text-left text-xs text-muted-foreground hover:bg-muted" onClick={() => setLimit(current => current + pageSize)}>{wt("MoreOptions")}</button>}
  </>;
}
