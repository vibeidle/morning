import { useEffect, useId, useMemo, useRef, useState, type Ref } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Check, FileText, UserRound, Users } from "lucide-react";
import { MatchBadge } from "@/components/entities/entity-ui";
import { EntityMentionChip, type EntityMentionKind } from "@/components/entity-mention-chip";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/form";
import { LibraryTree } from "@/components/workspace/library-tree";
import { client, unwrap, type Channel, type Schemas } from "@/lib/api";
import { channelKeys } from "@/lib/channels";
import { archiveReasonLabel, formatDirectoryChannelContext } from "@/lib/entities";
import { entitiesText } from "@/locales/entities";
import { formatMessage } from "@/locales/format-message";
import { afterCursor, useWorkspacePages } from "@/lib/workspace-listing";
import { basename, parseChannelReference } from "@/lib/workspace";
import { isRedactedURI, mergeWorkspaceRefs, sessionURIFromReference, type WorkspaceRefs } from "@/lib/workspace-refs";
import { face, readRows, readTable, rowSummary, rowTitle, type FieldInfo } from "@/lib/workspace-rows";
import { tableText as wt } from "@/locales/workspace";
import type { ReferenceCaption } from "./machine";
import { tableKeys } from "./window";

export function referenceIDs(field: FieldInfo, value: unknown): string[] {
  if (field.config.multiple) return Array.isArray(value) ? value.filter(id => typeof id === "string") : [];
  return typeof value === "string" ? [value] : [];
}

function nodeName(path: string, kind: string) {
  const name = basename(path);
  if (kind === "document") return name.replace(/\.md$/, "");
  if (kind === "table") return name.replace(/\.data$/, "");
  return name;
}

export function referenceCaptions(
  field: FieldInfo,
  ids: string[],
  refs?: WorkspaceRefs,
  overrides?: ReferenceCaption[],
): ReferenceCaption[] {
  return ids.map(id => {
    const override = overrides?.find(item => item.id === id);
    if (override) return override;
    if (field.kind === "relation") {
      const ref = refs?.rows?.[id];
      if (!ref) return { id, name: wt("ReferenceUnavailable"), unavailable: true };
      const title = ref.title?.trim();
      return {
        id,
        name: title ? rowSummary(title) : wt("Untitled"),
        unavailable: false,
      };
    }
    if (field.kind === "identity") {
      if (isRedactedURI(id)) {
        return { id, name: wt("ReferenceUnavailable"), unavailable: true };
      }
      const ref = refs?.identities?.[id];
      const label = ref?.name?.trim() || id;
      return { id, name: label, kind: ref?.kind };
    }
    if (field.kind === "message" || field.kind === "session") {
      if (isRedactedURI(id)) {
        return { id, name: wt("ReferenceUnavailable"), unavailable: true };
      }
      const sessionURI = sessionURIFromReference(id);
      const ref = sessionURI ? refs?.sessions?.[sessionURI] : undefined;
      const captionName = ref?.name?.trim() ?? "";
      const channelName = ref?.channelName?.trim() ?? "";
      const label = captionName || channelName || (field.kind === "message" ? wt("SourceMessage") : wt("SourceSession"));
      return { id, name: label };
    }
    const ref = refs?.files?.[id];
    const path = ref?.path;
    const kind = ref?.kind;
    return {
      id,
      name: path ? nodeName(path, kind ?? (path.endsWith(".md") ? "document" : "table")) : wt("ReferenceUnavailable"),
      path,
      kind,
      unavailable: !path,
    };
  });
}

export function referenceDuplicates(captions: ReferenceCaption[]) {
  const first = new Map<string, string>();
  const duplicates = new Set<string>();
  for (const { id, name } of captions) {
    const seen = first.get(name);
    if (seen && seen !== id) { duplicates.add(seen); duplicates.add(id); }
    else first.set(name, id);
  }
  return duplicates;
}

const shortID = (id: string) => id.slice(-6);

export function ReferenceChips({ field, captions, refs, duplicates, remove, follow }: {
  field: FieldInfo;
  captions: ReferenceCaption[];
  refs?: WorkspaceRefs;
  duplicates?: Set<string>;
  remove?: (index: number) => void;
  follow?: boolean;
}) {
  const expanded = !!remove || follow;
  const shown = expanded ? captions : captions.slice(0, 2);
  const mentionKind = field.kind as EntityMentionKind;
  return <span data-cell-value className={`flex min-w-0 items-center gap-1 ${expanded ? "flex-wrap" : "overflow-hidden"}`}>
    {shown.map((caption, index) => {
      const onRemove = remove && (() => remove(index));
      const key = `${caption.id}-${index}`;
      return (
        <EntityMentionChip
          key={key}
          kind={mentionKind}
          id={caption.id}
          refs={refs}
          name={caption.name}
          path={caption.path}
          itemKind={caption.kind}
          tableID={field.config.table}
          duplicate={Boolean(caption.duplicate || duplicates?.has(caption.id))}
          unavailable={caption.unavailable}
          follow={follow}
          remove={onRemove}
        />
      );
    })}
    {captions.length > shown.length && <span className="shrink-0 text-xs text-muted-foreground">+{captions.length - shown.length}</span>}
  </span>;
}

export function RelationPicker({ field, query, selected, inputRef, search, choose, removeLast, commit }: {
  field: FieldInfo; query: string; selected: string[]; inputRef: Ref<HTMLInputElement>; search: (text: string) => void;
  choose: (caption: ReferenceCaption) => void; removeLast: () => void; commit: (direction: "left" | "right") => void;
}) {
  const id = useId();
  const listRef = useRef<HTMLDivElement>(null);
  const [highlight, setHighlight] = useState(0);
  const target = field.config.table;
  const definition = useQuery({ queryKey: tableKeys.table(target ?? ""), queryFn: ({ signal }) => readTable(target!, signal), enabled: !!target, retry: false });
  const table = definition.data;
  const primary = table?.fields.find(item => item.id === table.primary);
  const secondary = table?.fields.find(item => item.id !== table.primary && ["text", "url", "number", "select", "multiSelect"].includes(item.kind));
  const searchable = primary?.kind === "text" || primary?.kind === "url";
  const needle = query.trim();
  const matches = useWorkspacePages(["table-core-relation", target, table?.definitionETag, needle], (after, signal) => readRows(table!, undefined, {
    fields: [primary?.id, secondary?.id].filter((id): id is string => !!id),
    filter: searchable && needle ? { field: primary.id, op: "contains", value: needle } : undefined,
    after, limit: 50,
  }, signal), afterCursor, { enabled: !!table });
  const matchRefs = useMemo(
    () => mergeWorkspaceRefs(...(matches.data?.pages.map(page => page.refs) ?? [])),
    [matches.data],
  );
  const choices = table ? (matches.data?.pages.flatMap(page => page.items) ?? []).map(row => ({
    id: row.rowID,
    name: rowTitle(table, row, wt("Untitled"), matchRefs),
    secondary: secondary && row.values[secondary.id] != null ? rowSummary(face(secondary, row.values[secondary.id], matchRefs)) : "",
  })) : [];
  const duplicates = referenceDuplicates(choices);
  const active = choices[highlight];
  const pick = (choice: typeof choices[number]) => {
    choose({ id: choice.id, name: choice.name, duplicate: duplicates.has(choice.id) });
    setHighlight(0);
  };
  useEffect(() => {
    listRef.current?.querySelector('[data-highlighted="true"]')?.scrollIntoView?.({ block: "nearest" });
  }, [highlight]);
  return <>
    <Input ref={inputRef} role="combobox" aria-label={wt("SearchRelatedRows")} aria-controls={id} aria-expanded="true" aria-activedescendant={active && `${id}-${highlight}`}
      placeholder={wt("SearchRelatedRows")} value={query} readOnly={!!table && !searchable} onChange={event => { search(event.target.value); setHighlight(0); }}
      onKeyDown={event => {
        if (event.nativeEvent.isComposing) return;
        if (event.key === "ArrowDown" || event.key === "ArrowUp") {
          event.preventDefault();
          setHighlight(current => Math.max(0, Math.min(choices.length - 1, current + (event.key === "ArrowDown" ? 1 : -1))));
        } else if (event.key === "Enter" && active) {
          event.preventDefault();
          pick(active);
        } else if (event.key === "Backspace" && !query && field.config.multiple) {
          event.preventDefault();
          removeLast();
        } else if (event.key === "Tab") {
          event.preventDefault();
          commit(event.shiftKey ? "left" : "right");
        }
      }} />
    {table && !searchable && <p className="px-2 py-1 text-xs text-muted-foreground">{wt("RelatedSearchUnavailable")}</p>}
    <div ref={listRef} id={id} role="listbox" aria-label={field.name} aria-multiselectable={field.config.multiple || undefined} className="mt-1 max-h-56 overflow-y-auto">
      {choices.map((choice, index) => <button type="button" role="option" id={`${id}-${index}`} key={choice.id} aria-selected={selected.includes(choice.id)} data-highlighted={index === highlight} tabIndex={-1}
        aria-label={[choice.name, duplicates.has(choice.id) && shortID(choice.id), choice.secondary].filter(Boolean).join(" ")}
        className="flex w-full items-center gap-2 rounded-control px-2 py-1 text-left hover:bg-hover data-[highlighted=true]:bg-hover" onMouseEnter={() => setHighlight(index)} onClick={() => pick(choice)}>
        <FileText aria-hidden className="size-4 shrink-0 text-muted-foreground" />
        <span className="min-w-0 flex-1">
          <span className="block truncate text-sm">{choice.name}{duplicates.has(choice.id) && <span className="ml-1 text-xs text-muted-foreground">{shortID(choice.id)}</span>}</span>
          {choice.secondary && <span className="block truncate text-xs text-muted-foreground">{choice.secondary}</span>}
        </span>
        {selected.includes(choice.id) && <Check aria-hidden className="size-4 shrink-0" />}
      </button>)}
    </div>
    {(definition.isFetching || matches.isFetching) && <p role="status" className="px-2 py-1 text-sm text-muted-foreground">{wt("Loading")}</p>}
    {(definition.error || matches.error) && <p role="alert" className="px-2 py-1 text-sm text-destructive">{wt("RowsLoadError")}</p>}
    {matches.isSuccess && !choices.length && <p className="px-2 py-1 text-sm text-muted-foreground">{wt("NoMatch")}</p>}
    {matches.hasNextPage && <Button type="button" variant="ghost" size="sm" disabled={matches.isFetching} onClick={() => void matches.fetchNextPage()}>{wt("More")}</Button>}
  </>;
}

export function PageLinkPicker({ selected, choose }: { selected?: string; choose: (caption: ReferenceCaption) => void }) {
  return <>
    <p className="px-2 pb-1 text-xs font-medium text-muted-foreground">{wt("PageLinkProperty")}</p>
    <div className="max-h-64 overflow-y-auto">
      <LibraryTree selected={selected ? { id: selected } : undefined} onOpen={entry => {
        if (entry.id && entry.path && entry.kind) choose({ id: entry.id, name: nodeName(entry.path, entry.kind), path: entry.path, kind: entry.kind });
      }} />
    </div>
  </>;
}

export function IdentityPicker({ field, query, selected, inputRef, search, choose, removeLast, commit }: {
  field: FieldInfo; query: string; selected: string[]; inputRef: Ref<HTMLInputElement>; search: (text: string) => void;
  choose: (caption: ReferenceCaption) => void; removeLast: () => void; commit: (direction: "left" | "right") => void;
}) {
  const id = useId();
  const queryClient = useQueryClient();
  const cachedChannels =
    queryClient.getQueryData<Channel[]>(channelKeys.all()) ??
    queryClient.getQueryData<Channel[]>(channelKeys.sidebar());
  const listRef = useRef<HTMLDivElement>(null);
  const [highlight, setHighlight] = useState(0);
  const needle = query.trim();
  const directory = useQuery({
    queryKey: ["table-core-directory", needle],
    queryFn: async ({ signal }) => unwrap<Schemas["http.DirectoryResp"]>(client.GET("/api/v1/directory", { params: { query: { keyword: needle || undefined, limit: 50 } }, signal })),
    retry: false,
  });
  const choices = (directory.data?.items ?? []).map(item => {
    const chCtx = formatDirectoryChannelContext(item, cachedChannels);
    const detail = item.notePreview || item.summary || "";
    const secondary = [chCtx.full || item.sourceID, detail].filter(Boolean).join(" · ");
    return {
      id: item.identityURI,
      name: item.name || item.sourceID,
      kind: item.kind,
      secondary,
      item,
    };
  });
  const excludedChannels = directory.data?.coverage?.excludedChannels ?? [];
  const active = choices[highlight];
  const pick = (choice: typeof choices[number]) => {
    choose({ id: choice.id, name: choice.name, kind: choice.kind });
    setHighlight(0);
  };
  useEffect(() => {
    listRef.current?.querySelector('[data-highlighted="true"]')?.scrollIntoView?.({ block: "nearest" });
  }, [highlight]);
  return <>
    <Input ref={inputRef} role="combobox" aria-label={wt("SearchEntities")} aria-controls={id} aria-expanded="true" aria-activedescendant={active && `${id}-${highlight}`}
      placeholder={wt("SearchEntities")} value={query} onChange={event => { search(event.target.value); setHighlight(0); }}
      onKeyDown={event => {
        if (event.nativeEvent.isComposing) return;
        if (event.key === "ArrowDown" || event.key === "ArrowUp") {
          event.preventDefault();
          setHighlight(current => Math.max(0, Math.min(choices.length - 1, current + (event.key === "ArrowDown" ? 1 : -1))));
        } else if (event.key === "Enter" && active) {
          event.preventDefault();
          pick(active);
        } else if (event.key === "Backspace" && !query && field.config.multiple) {
          event.preventDefault();
          removeLast();
        } else if (event.key === "Tab") {
          event.preventDefault();
          commit(event.shiftKey ? "left" : "right");
        }
      }} />
    <div ref={listRef} id={id} role="listbox" aria-label={field.name} aria-multiselectable={field.config.multiple || undefined} className="mt-1 max-h-56 overflow-y-auto">
      {excludedChannels.length > 0 && (
        <p className="mb-1 rounded-control bg-muted/50 px-2 py-1 text-[11px] text-muted-foreground" data-picker-sync-hint="">
          {formatMessage(entitiesText.pickerInitialSyncHint, { count: excludedChannels.length })}
        </p>
      )}
      {choices.map((choice, index) => {
        const Icon = choice.kind === "group" ? Users : UserRound;
        return <button type="button" role="option" id={`${id}-${index}`} key={choice.id} aria-selected={selected.includes(choice.id)} data-highlighted={index === highlight} tabIndex={-1}
          className="flex w-full items-center gap-2 rounded-control px-2 py-1 text-left hover:bg-hover data-[highlighted=true]:bg-hover" onMouseEnter={() => setHighlight(index)} onClick={() => pick(choice)}>
          <Icon aria-hidden className="size-4 shrink-0 text-muted-foreground" />
          <span className="min-w-0 flex-1">
            <span className="flex items-center gap-1.5">
              <span className="truncate text-sm">{choice.name}</span>
              <MatchBadge item={choice.item} />
              {choice.item.orphaned && (
                <span className="shrink-0 rounded bg-muted px-1 py-0.5 text-[10px] text-muted-foreground">
                  {archiveReasonLabel(choice.item.archiveReason)}
                </span>
              )}
              {!choice.item.orphaned && choice.item.channelOnline === false && (
                <span className="shrink-0 rounded bg-muted px-1 py-0.5 text-[10px] text-muted-foreground">
                  {entitiesText.channelOffline}
                </span>
              )}
            </span>
            {choice.secondary && <span className="block truncate text-xs text-muted-foreground">{choice.secondary}</span>}
          </span>
          {selected.includes(choice.id) && <Check aria-hidden className="size-4 shrink-0" />}
        </button>;
      })}
    </div>
    {directory.isFetching && <p role="status" className="px-2 py-1 text-sm text-muted-foreground">{wt("Loading")}</p>}
    {directory.error && <p role="alert" className="px-2 py-1 text-sm text-destructive">{wt("RowsLoadError")}</p>}
    {directory.isSuccess && !choices.length && <p className="px-2 py-1 text-sm text-muted-foreground">{wt("NoMatches")}</p>}
  </>;
}

export function URIRefPicker({ field, query, inputRef, search, choose, removeLast, commit }: {
  field: FieldInfo; query: string; inputRef: Ref<HTMLInputElement>; search: (text: string) => void;
  choose: (caption: ReferenceCaption) => void; removeLast: () => void; commit: (direction: "left" | "right") => void;
}) {
  const [invalid, setInvalid] = useState(false);
  const expectedKind = field.kind === "message" ? "message" : "session";
  const placeholder = wt(expectedKind === "message" ? "EnterMessageURI" : "EnterSessionURI");
  const submit = () => {
    const trimmed = query.trim();
    const parsed = parseChannelReference(trimmed);
    if (!parsed || parsed.kind !== expectedKind) {
      setInvalid(true);
      return;
    }
    setInvalid(false);
    const label = parsed.kind === "message" ? `${parsed.sessionID} · ${parsed.messageID}` : parsed.sessionID;
    choose({ id: trimmed, name: label });
  };
  return <div className="grid gap-1.5">
    <div className="flex gap-1.5">
      <Input ref={inputRef} aria-label={placeholder} aria-invalid={invalid || undefined} placeholder={placeholder} value={query}
        onChange={event => { setInvalid(false); search(event.target.value); }}
        onKeyDown={event => {
          if (event.nativeEvent.isComposing) return;
          if (event.key === "Enter") {
            event.preventDefault();
            submit();
          } else if (event.key === "Backspace" && !query && field.config.multiple) {
            event.preventDefault();
            removeLast();
          } else if (event.key === "Tab") {
            event.preventDefault();
            commit(event.shiftKey ? "left" : "right");
          }
        }} />
      <Button type="button" size="sm" variant="outline" onClick={submit}>{wt("Add")}</Button>
    </div>
    {invalid && <p role="alert" className="px-1 text-xs text-destructive">{wt("PasteInvalidReference")}</p>}
  </div>;
}
