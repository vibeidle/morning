import { QueryClientContext } from "@tanstack/react-query";
import { Check, Plus, Tag, X } from "lucide-react";
import { useContext, useEffect, useMemo, useState, type ReactNode } from "react";
import { toast } from "sonner";
import { optionClasses } from "@/components/table/editor-ui";
import { Input } from "@/components/ui/form";
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/menu";
import { errorMessage } from "@/lib/api";
import { cn } from "@/lib/utils";
import { resolveOptionColorIndex } from "@/lib/workspace-fields";
import {
  enqueueWorkspaceNodeMetaUpdate,
  hasPendingWorkspaceNodeMeta,
  useWorkspaceSummary,
  workspaceKeys,
} from "@/lib/workspace-listing";
import { formatMessage } from "@/locales/format-message";
import { shellText } from "@/locales/workspace";

export function nodeTagColorClass(tagName: string): string {
  return optionClasses[resolveOptionColorIndex({ name: tagName })];
}

export function NodeTagPill({
  tag,
  onRemove,
  className,
}: {
  tag: string;
  onRemove?: () => void;
  className?: string;
}) {
  return (
    <span
      className={cn(
        "inline-flex max-w-[140px] items-center gap-1 rounded-pill px-2 py-0.5 text-[11px] leading-4 font-medium",
        nodeTagColorClass(tag),
        className,
      )}
    >
      <span className="truncate">{tag}</span>
      {onRemove && (
        <button
          type="button"
          aria-label={`${shellText("Remove")} ${tag}`}
          onClick={(e) => {
            e.stopPropagation();
            onRemove();
          }}
          className="inline-flex size-3.5 shrink-0 items-center justify-center rounded-full hover:bg-black/10 dark:hover:bg-white/15"
        >
          <X className="size-2.5" aria-hidden />
        </button>
      )}
    </span>
  );
}

function TagSummarySubscriber({ enabled, onTags }: { enabled: boolean; onTags: (names: string[]) => void }) {
  const summaryQuery = useWorkspaceSummary(enabled);
  const names = useMemo(() => (summaryQuery.data?.tags ?? []).map((entry) => entry.name), [summaryQuery.data?.tags]);
  useEffect(() => {
    onTags(names);
  }, [names, onTags]);
  return null;
}

export function NodeTagPopover({
  nodeID,
  nodePath,
  tags,
  readOnly = false,
  open: controlledOpen,
  onOpenChange: controlledOnOpenChange,
  onSaved,
  trigger,
}: {
  nodeID?: string;
  nodePath?: string;
  tags: readonly string[];
  readOnly?: boolean;
  open?: boolean;
  onOpenChange?: (open: boolean) => void;
  onSaved?: (nextTags: string[]) => void;
  trigger?: ReactNode;
}) {
  const queryClient = useContext(QueryClientContext);
  const [uncontrolledOpen, setUncontrolledOpen] = useState(false);
  const open = controlledOpen ?? uncontrolledOpen;
  const setOpen = controlledOnOpenChange ?? setUncontrolledOpen;
  const [query, setQuery] = useState("");
  const [summaryTags, setSummaryTags] = useState<string[]>([]);
  const [draftTags, setDraftTags] = useState<string[]>(() => [...tags]);
  const target = useMemo(() => (nodeID ? { nodeID } : { path: nodePath }), [nodeID, nodePath]);

  useEffect(() => {
    if (hasPendingWorkspaceNodeMeta(target)) return;
    setDraftTags([...tags]);
  }, [tags, target]);

  const knownTags = useMemo(() => {
    const names = new Set<string>();
    for (const t of draftTags) names.add(t);
    for (const name of summaryTags) names.add(name);
    return [...names];
  }, [draftTags, summaryTags]);

  const trimmed = query.trim();
  const filtered = useMemo(() => {
    if (!trimmed) return knownTags;
    const lower = trimmed.toLowerCase();
    return knownTags.filter((name) => name.toLowerCase().includes(lower));
  }, [knownTags, trimmed]);

  const canCreate = Boolean(
    trimmed &&
      !trimmed.includes(",") &&
      !/[\r\n\t]/.test(trimmed) &&
      trimmed.length <= 32 &&
      !knownTags.includes(trimmed) &&
      draftTags.length < 16,
  );

  const saveTags = (nextTags: string[]) => {
    if (readOnly || (!nodeID && !nodePath)) return;
    setDraftTags(nextTags);
    onSaved?.(nextTags);
    enqueueWorkspaceNodeMetaUpdate(
      target,
      { tags: nextTags },
      {
        onSettled: (updated, isLatest) => {
          if (!isLatest) return;
          const persisted = updated.tags ?? nextTags;
          setDraftTags(persisted);
          onSaved?.(persisted);
          if (queryClient) {
            void queryClient.invalidateQueries({ queryKey: workspaceKeys.summary() });
            void queryClient.invalidateQueries({ queryKey: workspaceKeys.nodesPrefix() });
            void queryClient.invalidateQueries({ queryKey: workspaceKeys.childrenPrefix() });
            void queryClient.invalidateQueries({ queryKey: workspaceKeys.nodePrefix() });
          }
        },
        onError: (err) => toast.error(errorMessage(err)),
      },
    );
  };

  const toggleTag = (tagName: string) => {
    if (draftTags.includes(tagName)) {
      saveTags(draftTags.filter((t) => t !== tagName));
    } else if (draftTags.length < 16) {
      saveTags([...draftTags, tagName]);
    }
  };

  if (readOnly) {
    return trigger ? <>{trigger}</> : null;
  }

  return (
    <Popover
      open={open}
      onOpenChange={(nextOpen) => {
        setOpen(nextOpen);
        if (!nextOpen) setQuery("");
      }}
    >
      {trigger && <PopoverTrigger asChild>{trigger}</PopoverTrigger>}
      {queryClient && open && <TagSummarySubscriber enabled={open} onTags={setSummaryTags} />}
      <PopoverContent align="start" className="w-60 p-2" aria-label={shellText("LibraryEditTags")}>
        <div className="grid gap-1.5">
          <Input
            autoFocus
            autoCapitalize="none"
            autoCorrect="off"
            spellCheck={false}
            autoComplete="off"
            value={query}
            aria-label={shellText("LibraryAddTagPlaceholder")}
            placeholder={shellText("LibraryAddTagPlaceholder")}
            className="h-7 px-2 text-xs"
            onChange={(e) => setQuery(e.target.value)}
            onKeyDown={(e) => {
              if (e.nativeEvent.isComposing) return;
              if (e.key === "Enter" && canCreate) {
                e.preventDefault();
                saveTags([...draftTags, trimmed]);
                setQuery("");
              }
            }}
          />
          <div className="max-h-48 overflow-y-auto py-0.5">
            {filtered.map((tagName) => {
              const selected = draftTags.includes(tagName);
              return (
                <button
                  key={tagName}
                  type="button"
                  onClick={() => toggleTag(tagName)}
                  className="flex h-7 w-full items-center gap-2 rounded-control px-2 text-left text-xs hover:bg-hover"
                >
                  <span className={cn("inline-flex size-2.5 shrink-0 rounded-full", nodeTagColorClass(tagName))} />
                  <span className="min-w-0 flex-1 truncate">{tagName}</span>
                  {selected && <Check className="size-3.5 shrink-0 text-primary" aria-hidden />}
                </button>
              );
            })}
            {canCreate && (
              <button
                type="button"
                onClick={() => {
                  saveTags([...draftTags, trimmed]);
                  setQuery("");
                }}
                className="flex h-7 w-full items-center gap-1.5 rounded-control px-2 text-left text-xs font-medium text-primary hover:bg-hover"
              >
                <Plus className="size-3.5 shrink-0" aria-hidden />
                <span className="truncate">{formatMessage(shellText("LibraryCreateTag"), { name: trimmed })}</span>
              </button>
            )}
            {filtered.length === 0 && !canCreate && (
              <div className="flex items-center gap-1.5 px-2 py-2 text-xs text-muted-foreground">
                <Tag className="size-3.5 shrink-0" aria-hidden />
                <span>{shellText("LibraryTagsEmpty")}</span>
              </div>
            )}
          </div>
        </div>
      </PopoverContent>
    </Popover>
  );
}
