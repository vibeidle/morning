import { useEffect, useId, useMemo, useRef, useState } from "react";
import { Check, ChevronsUpDown, Search, Table2 } from "lucide-react";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/form";
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/menu";
import { client, errorMessage, unwrap, type Schemas } from "@/lib/api";
import { readNode } from "@/lib/workspace";
import { tableText } from "@/locales/workspace";

export type TablePickerOption = {
  nodeID: string;
  parentID?: string;
  path: string;
  name: string;
};

export type TablePickerComboboxProps = {
  value?: string;
  onChange: (tableID: string | undefined, option?: TablePickerOption) => void;
  currentTablePath?: string;
  currentParentID?: string;
  excludeTableID?: string;
  placeholder?: string;
  disabled?: boolean;
  ariaLabel?: string;
};

function parentDirectory(filePath?: string): string | undefined {
  if (!filePath) return undefined;
  const normalized = filePath.replace(/\/+$/, "");
  const slash = normalized.lastIndexOf("/");
  if (slash <= 0) return "/";
  return normalized.slice(0, slash);
}

function otherSubtitle(filePath: string): string {
  const dir = parentDirectory(filePath);
  if (!dir || dir === "/") return filePath;
  return `${dir} · ${filePath}`;
}

export function TablePickerCombobox({
  value,
  onChange,
  currentTablePath,
  currentParentID,
  excludeTableID,
  placeholder,
  disabled,
  ariaLabel,
}: TablePickerComboboxProps) {
  const listboxID = useId();
  const [open, setOpen] = useState(false);
  const [query, setQuery] = useState("");
  const [items, setItems] = useState<TablePickerOption[]>([]);
  const [loading, setLoading] = useState(false);
  const [loadError, setLoadError] = useState<string>();
  const [activeIndex, setActiveIndex] = useState(0);
  const [resolvingManual, setResolvingManual] = useState(false);
  const loadedRef = useRef(false);
  const searchInputRef = useRef<HTMLInputElement>(null);

  useEffect(() => {
    if (!open && !value && loadedRef.current) return;
    if (!open && loadedRef.current) return;
    const controller = new AbortController();
    setLoading(true);
    setLoadError(undefined);
    void unwrap<Schemas["http.WorkspaceNodeMatchResp"][]>(
      client.GET("/api/v1/workspace/nodes", {
        params: { query: { kind: "table", limit: 100 } },
        signal: controller.signal,
      }),
    )
      .then((matches) => {
        if (controller.signal.aborted) return;
        const normalized: TablePickerOption[] = [];
        for (const match of matches ?? []) {
          if (match.kind !== "table") continue;
          const nodeID = match.nodeID || match.path;
          normalized.push({
            nodeID,
            parentID: match.parentID,
            path: match.path,
            name: match.name,
          });
        }
        setItems(normalized);
        loadedRef.current = true;
      })
      .catch((err) => {
        if (controller.signal.aborted) return;
        setLoadError(errorMessage(err));
      })
      .finally(() => {
        if (!controller.signal.aborted) setLoading(false);
      });
    return () => controller.abort();
  }, [open, value]);

  const currentDir = useMemo(() => parentDirectory(currentTablePath), [currentTablePath]);

  const { siblings, others, flat } = useMemo(() => {
    const needle = query.trim().toLowerCase();
    const sibs: TablePickerOption[] = [];
    const rest: TablePickerOption[] = [];
    for (const item of items) {
      if (excludeTableID && item.nodeID === excludeTableID) continue;
      if (
        needle &&
        !item.name.toLowerCase().includes(needle) &&
        !item.path.toLowerCase().includes(needle) &&
        !item.nodeID.toLowerCase().includes(needle)
      ) {
        continue;
      }
      const isSibling =
        (!!currentParentID && !!item.parentID && item.parentID === currentParentID) ||
        (!!currentDir && parentDirectory(item.path) === currentDir);
      if (isSibling) sibs.push(item);
      else rest.push(item);
    }
    return { siblings: sibs, others: rest, flat: [...sibs, ...rest] };
  }, [items, excludeTableID, query, currentParentID, currentDir]);

  useEffect(() => {
    setActiveIndex(0);
  }, [query, open]);

  const selected = useMemo(
    () => items.find((item) => item.nodeID === value || item.path === value),
    [items, value],
  );

  function selectOption(option: TablePickerOption) {
    onChange(option.nodeID, option);
    setOpen(false);
    setQuery("");
  }

  async function resolveManualTarget() {
    const trimmed = query.trim();
    if (!trimmed) return;
    setResolvingManual(true);
    setLoadError(undefined);
    try {
      const node = await readNode(trimmed.startsWith("/") ? { path: trimmed } : { nodeID: trimmed });
      if (node.kind !== "table" || !node.id) {
        throw new Error(tableText("RelationTargetName"));
      }
      const option: TablePickerOption = {
        nodeID: node.id,
        path: node.path ?? trimmed,
        name: node.definition?.name ?? node.path ?? node.id,
      };
      setItems((prev) => (prev.some((entry) => entry.nodeID === option.nodeID) ? prev : [...prev, option]));
      selectOption(option);
    } catch (err) {
      setLoadError(errorMessage(err));
    } finally {
      setResolvingManual(false);
    }
  }

  const trimmedQuery = query.trim();
  const canResolveManual = trimmedQuery.length > 0 && (trimmedQuery.startsWith("/") || trimmedQuery.startsWith("node_"));

  return (
    <Popover open={open} onOpenChange={setOpen}>
      <PopoverTrigger asChild>
        <Button
          type="button"
          variant="outline"
          role="combobox"
          aria-expanded={open}
          aria-controls={listboxID}
          aria-label={ariaLabel ?? tableText("RelationTargetName")}
          disabled={disabled}
          className="w-full justify-between font-normal"
        >
          <span className="flex min-w-0 items-center gap-2 truncate">
            <Table2 className="size-3.5 shrink-0 text-muted-foreground" />
            {selected ? (
              <span className="flex min-w-0 items-center gap-1.5 truncate">
                <span className="truncate font-medium text-foreground">{selected.name}</span>
                <span className="truncate text-xs text-muted-foreground">{selected.path}</span>
              </span>
            ) : value ? (
              <span className="truncate font-mono text-xs">{value}</span>
            ) : (
              <span className="truncate text-muted-foreground">{placeholder ?? tableText("SelectTargetTable")}</span>
            )}
          </span>
          <ChevronsUpDown className="ml-2 size-3.5 shrink-0 text-muted-foreground" />
        </Button>
      </PopoverTrigger>
      <PopoverContent align="start" className="w-[340px] max-w-[calc(100vw-2rem)] p-0">
        <div className="flex items-center gap-2 border-b px-2.5 py-2">
          <Search className="size-3.5 shrink-0 text-muted-foreground" />
          <Input
            ref={searchInputRef}
            autoFocus
            value={query}
            aria-label={tableText("SearchTables")}
            placeholder={tableText("SearchTables")}
            className="h-7 border-0 px-0 shadow-none focus-visible:ring-0"
            onChange={(event) => setQuery(event.target.value)}
            onKeyDown={(event) => {
              if (event.key === "ArrowDown") {
                event.preventDefault();
                if (flat.length > 0) setActiveIndex((prev) => (prev + 1) % flat.length);
              } else if (event.key === "ArrowUp") {
                event.preventDefault();
                if (flat.length > 0) setActiveIndex((prev) => (prev - 1 + flat.length) % flat.length);
              } else if (event.key === "Enter") {
                event.preventDefault();
                const picked = flat[activeIndex];
                if (picked) selectOption(picked);
                else if (canResolveManual) void resolveManualTarget();
              } else if (event.key === "Escape") {
                event.preventDefault();
                setOpen(false);
              }
            }}
          />
        </div>
        <div
          id={listboxID}
          role="listbox"
          aria-label={ariaLabel ?? tableText("RelationTargetName")}
          className="max-h-64 overflow-y-auto p-1"
        >
          {loading && items.length === 0 ? (
            <p className="px-2 py-3 text-center text-xs text-muted-foreground">{tableText("Loading")}</p>
          ) : flat.length === 0 ? (
            <div className="grid gap-1.5 px-2 py-3 text-center">
              <p className="text-xs text-muted-foreground">{tableText("NoTablesFound")}</p>
              {canResolveManual && (
                <Button
                  type="button"
                  size="sm"
                  variant="outline"
                  disabled={resolvingManual}
                  onClick={() => void resolveManualTarget()}
                >
                  {tableText("UseReference")}: {trimmedQuery}
                </Button>
              )}
            </div>
          ) : (
            <>
              {siblings.length > 0 && (
                <div role="group" aria-label={tableText("SameFolderTables")}>
                  <div className="px-2 py-1 text-[11px] font-medium text-muted-foreground">
                    {tableText("SameFolderTables")}
                  </div>
                  {siblings.map((item, idx) => {
                    const isSelected = item.nodeID === value;
                    const isActive = activeIndex === idx;
                    return (
                      <button
                        key={item.nodeID}
                        type="button"
                        role="option"
                        aria-selected={isSelected}
                        data-active={isActive ? "true" : undefined}
                        onMouseEnter={() => setActiveIndex(idx)}
                        onClick={() => selectOption(item)}
                        className={`flex w-full items-center gap-2 rounded-control px-2 py-1.5 text-left text-sm transition-colors ${
                          isActive ? "bg-muted text-foreground" : "hover:bg-muted/70"
                        }`}
                      >
                        <Table2 className="size-3.5 shrink-0 text-muted-foreground" />
                        <span className="min-w-0 flex-1">
                          <span className="block truncate font-medium">{item.name}</span>
                          <span className="block truncate text-xs text-muted-foreground">{item.path}</span>
                        </span>
                        {isSelected && <Check className="size-3.5 shrink-0 text-primary" />}
                      </button>
                    );
                  })}
                </div>
              )}
              {others.length > 0 && (
                <div role="group" aria-label={tableText("OtherTables")}>
                  {siblings.length > 0 && (
                    <div className="mt-1 border-t px-2 pt-2 pb-1 text-[11px] font-medium text-muted-foreground">
                      {tableText("OtherTables")}
                    </div>
                  )}
                  {others.map((item, idx) => {
                    const flatIdx = siblings.length + idx;
                    const isSelected = item.nodeID === value;
                    const isActive = activeIndex === flatIdx;
                    return (
                      <button
                        key={item.nodeID}
                        type="button"
                        role="option"
                        aria-selected={isSelected}
                        data-active={isActive ? "true" : undefined}
                        onMouseEnter={() => setActiveIndex(flatIdx)}
                        onClick={() => selectOption(item)}
                        className={`flex w-full items-center gap-2 rounded-control px-2 py-1.5 text-left text-sm transition-colors ${
                          isActive ? "bg-muted text-foreground" : "hover:bg-muted/70"
                        }`}
                      >
                        <Table2 className="size-3.5 shrink-0 text-muted-foreground" />
                        <span className="min-w-0 flex-1">
                          <span className="block truncate font-medium">{item.name}</span>
                          <span className="block truncate text-xs text-muted-foreground">
                            {otherSubtitle(item.path)}
                          </span>
                        </span>
                        {isSelected && <Check className="size-3.5 shrink-0 text-primary" />}
                      </button>
                    );
                  })}
                </div>
              )}
            </>
          )}
          {loadError && (
            <p role="alert" className="px-2 py-1.5 text-xs text-destructive">
              {loadError}
            </p>
          )}
        </div>
      </PopoverContent>
    </Popover>
  );
}
