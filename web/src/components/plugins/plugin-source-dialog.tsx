import { useQuery } from "@tanstack/react-query";
import { Check, Copy, Folder, X } from "lucide-react";
import { Dialog as DialogPrimitive } from "radix-ui";
import { useEffect, useMemo, useRef, useState } from "react";
import { toast } from "sonner";
import { Button } from "@/components/ui/button";
import { Badge, LoadError, Skeleton } from "@/components/ui/display";
import { copyTextToClipboard } from "@/lib/clipboard";
import { formatBytes, tokenizeCodeLines, type CodeTokenKind } from "@/lib/plugin-helpers";
import { pluginFilesQuery } from "@/lib/plugins";
import { cn } from "@/lib/utils";
import { formatMessage } from "@/locales/format-message";
import { pt } from "@/locales/plugins";

const TOKEN_CLASS: Record<CodeTokenKind, string> = {
  plain: "",
  comment: "text-muted-foreground",
  string: "text-[var(--document-code-string)]",
  keyword: "text-[var(--document-code-keyword)]",
  number: "text-[var(--document-code-type)]",
};

function sortFileEntries<T extends { path: string }>(files: readonly T[]): T[] {
  const rankRoot = (p: string) => {
    if (p === "plugin.json") return 1;
    if (p === "README.md") return 2;
    return 9;
  };
  return [...files].sort((a, b) => {
    const da = a.path.includes("/") ? 1 : 0;
    const db = b.path.includes("/") ? 1 : 0;
    if (da !== db) return da - db;
    if (da === 0) {
      const ra = rankRoot(a.path);
      const rb = rankRoot(b.path);
      if (ra !== rb) return ra - rb;
    }
    return a.path.localeCompare(b.path);
  });
}

export function PluginSourceDialog({
  open,
  onOpenChange,
  pluginName,
  pluginTitle,
  initialFile,
  versionKey,
}: {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  pluginName: string;
  pluginTitle?: string;
  initialFile?: string;
  versionKey?: string;
}) {
  const [selectedPath, setSelectedPath] = useState(initialFile || "");
  const [copiedPath, setCopiedPath] = useState("");
  const codeBoxRef = useRef<HTMLDivElement>(null);

  useEffect(() => {
    if (open) {
      setSelectedPath(initialFile || "");
      setCopiedPath("");
    }
  }, [open, pluginName, initialFile]);

  const listQuery = useQuery({
    ...pluginFilesQuery(pluginName, undefined, versionKey),
    enabled: open && Boolean(pluginName),
  });

  const sortedFiles = useMemo(() => sortFileEntries(listQuery.data?.files ?? []), [listQuery.data?.files]);

  const activePath = useMemo(() => {
    if (selectedPath && sortedFiles.some((f) => f.path === selectedPath)) return selectedPath;
    if (initialFile && sortedFiles.some((f) => f.path === initialFile)) return initialFile;
    return sortedFiles[0]?.path ?? selectedPath;
  }, [selectedPath, initialFile, sortedFiles]);

  const fileQuery = useQuery({
    ...pluginFilesQuery(pluginName, activePath, versionKey),
    enabled: open && Boolean(pluginName && activePath),
  });

  useEffect(() => {
    if (codeBoxRef.current) {
      codeBoxRef.current.scrollTop = 0;
      codeBoxRef.current.scrollLeft = 0;
    }
  }, [activePath]);

  const groupedDirs = useMemo(() => {
    const dirs: string[] = [];
    const byDir = new Map<string, typeof sortedFiles>();
    for (const file of sortedFiles) {
      const slash = file.path.lastIndexOf("/");
      const dir = slash >= 0 ? file.path.slice(0, slash) : "";
      if (!byDir.has(dir)) {
        dirs.push(dir);
        byDir.set(dir, []);
      }
      byDir.get(dir)!.push(file);
    }
    return dirs.map((dir) => ({ dir, files: byDir.get(dir)! }));
  }, [sortedFiles]);

  const displayTitle = pluginTitle && pluginTitle.length <= 24 ? pluginTitle : pluginName;
  const content = fileQuery.data?.content;
  const previewable = fileQuery.data?.previewable !== false && typeof content === "string";
  const reason = fileQuery.data?.reason;
  const size = fileQuery.data?.size ?? sortedFiles.find((f) => f.path === activePath)?.size;

  const lines = useMemo(
    () => (previewable && typeof content === "string" ? tokenizeCodeLines(content, activePath) : []),
    [previewable, content, activePath],
  );
  const isMarkdown = /\.md$/i.test(activePath);
  const metaText = [
    previewable && lines.length > 0 ? formatMessage(pt("SourceLinesCount"), { count: lines.length }) : null,
    size !== undefined ? formatBytes(size) : null,
  ]
    .filter(Boolean)
    .join(" · ");

  const handleCopy = async () => {
    if (!previewable || typeof content !== "string") return;
    try {
      await copyTextToClipboard(content);
      setCopiedPath(activePath);
      window.setTimeout(() => setCopiedPath((prev) => (prev === activePath ? "" : prev)), 1600);
    } catch {
      toast.error(pt("CopyFailed"));
    }
  };

  return (
    <DialogPrimitive.Root open={open} onOpenChange={onOpenChange}>
      <DialogPrimitive.Portal>
        <DialogPrimitive.Overlay className="fixed inset-0 z-50 bg-scrim data-[state=open]:animate-in data-[state=open]:fade-in-0 data-[state=closed]:animate-out data-[state=closed]:fade-out-0" />
        <DialogPrimitive.Content
          aria-label={formatMessage(pt("SourceTitleSuffix"), { title: displayTitle })}
          className="fixed top-1/2 left-1/2 z-50 flex h-[min(680px,calc(100dvh-2rem))] w-[min(1040px,calc(100%-2rem))] -translate-x-1/2 -translate-y-1/2 flex-col overflow-hidden rounded-xl border bg-popover text-popover-foreground shadow-dialog outline-none"
        >
          <DialogPrimitive.Description className="sr-only">
            {formatMessage(pt("SourceTitleSuffix"), { title: displayTitle })}
          </DialogPrimitive.Description>

          <header className="flex h-[52px] shrink-0 items-center gap-2.5 border-b border-border px-5 pr-3">
            <DialogPrimitive.Title className="truncate text-sm font-semibold text-foreground">
              {displayTitle}
            </DialogPrimitive.Title>
            {activePath && (
              <span className="truncate font-mono text-xs text-muted-foreground">{activePath}</span>
            )}
            <Badge tone="neutral" className="shrink-0 rounded-[4px] border-0 px-1.5 py-0 text-xs font-normal">
              {pt("ReadOnly")}
            </Badge>
            <span className="flex-1" />
            <DialogPrimitive.Close asChild>
              <Button variant="ghost" size="icon-sm" aria-label={pt("Close")}>
                <X className="size-4" />
              </Button>
            </DialogPrimitive.Close>
          </header>

          <div className="flex min-h-0 flex-1 flex-col sm:flex-row">
            <nav
              aria-label={pt("SourceFilesNavLabel")}
              className="max-h-44 shrink-0 overflow-y-auto border-b border-border bg-sidebar p-2 sm:max-h-none sm:w-[232px] sm:border-r sm:border-b-0"
            >
              {listQuery.isPending ? (
                <div className="grid gap-1.5 p-1">
                  <Skeleton className="h-6" />
                  <Skeleton className="h-6" />
                  <Skeleton className="h-6" />
                </div>
              ) : listQuery.isError ? (
                <div className="p-2">
                  <LoadError resource="plugins" error={listQuery.error} onRetry={() => void listQuery.refetch()} />
                </div>
              ) : sortedFiles.length === 0 ? (
                <p className="p-2 text-xs text-muted-foreground">{pt("SourceEmpty")}</p>
              ) : (
                <div className="grid gap-0.5">
                  {groupedDirs.map((group) => (
                    <div key={group.dir || "__root"}>
                      {group.dir && (
                        <div className="mt-1 flex min-h-7 items-center gap-2 px-2 text-xs text-faint">
                          <Folder className="size-3.5 shrink-0" aria-hidden />
                          <span className="truncate">{group.dir}</span>
                        </div>
                      )}
                      {group.files.map((file) => {
                        const fileName = file.path.split("/").at(-1) ?? file.path;
                        const active = file.path === activePath;
                        return (
                          <button
                            key={file.path}
                            type="button"
                            title={file.path}
                            aria-current={active ? "true" : undefined}
                            onClick={() => setSelectedPath(file.path)}
                            className={cn(
                              "flex min-h-7 w-full items-center rounded-control px-2 text-left text-xs transition-colors outline-none focus-visible:ring-2 focus-visible:ring-ring",
                              group.dir ? "pl-6" : "pl-2",
                              active
                                ? "sidebar-active font-medium text-foreground"
                                : "text-muted-foreground hover:bg-hover hover:text-foreground",
                            )}
                          >
                            <span className="truncate">{fileName}</span>
                          </button>
                        );
                      })}
                    </div>
                  ))}
                </div>
              )}
            </nav>

            <section className="flex min-h-0 min-w-0 flex-1 flex-col bg-card">
              <div className="flex h-9 shrink-0 items-center justify-between gap-3 border-b border-border-subtle px-4 pr-2">
                <span className="text-xs tabular text-muted-foreground">{metaText}</span>
                <Button
                  variant="ghost"
                  size="sm"
                  disabled={!previewable}
                  title={pt("CopyCode")}
                  onClick={() => void handleCopy()}
                  className="h-6 px-2 text-xs"
                >
                  {copiedPath === activePath ? <Check className="size-3" /> : <Copy className="size-3" />}
                  {copiedPath === activePath ? pt("Copied") : pt("Copy")}
                </Button>
              </div>

              {fileQuery.isPending ? (
                <div className="grid gap-2 p-4">
                  <Skeleton className="h-4 w-2/3" />
                  <Skeleton className="h-4 w-5/6" />
                  <Skeleton className="h-4 w-1/2" />
                </div>
              ) : fileQuery.isError ? (
                <div className="p-4">
                  <LoadError resource="plugins" error={fileQuery.error} onRetry={() => void fileQuery.refetch()} />
                </div>
              ) : !previewable ? (
                <div className="m-auto p-6 text-center text-sm text-muted-foreground">
                  {reason === "binary" ? pt("SourceBinary") : pt("SourceTooLarge")}
                </div>
              ) : (
                <div
                  ref={codeBoxRef}
                  role="region"
                  aria-label={activePath}
                  tabIndex={0}
                  className="min-h-0 flex-1 overflow-auto overscroll-contain py-2.5 font-mono text-xs leading-[1.7] outline-none"
                >
                  {lines.map((line) => (
                    <div
                      key={line.lineNumber}
                      className={cn("flex", isMarkdown ? "w-full" : "w-max min-w-full")}
                    >
                      <span
                        aria-hidden="true"
                        className="sticky left-0 w-12 shrink-0 bg-card pr-3.5 text-right text-faint select-none"
                      >
                        {line.lineNumber}
                      </span>
                      <span
                        className={cn(
                          "pr-5",
                          isMarkdown ? "min-w-0 flex-1 whitespace-pre-wrap wrap-anywhere" : "whitespace-pre",
                        )}
                      >
                        {line.tokens.length === 0
                          ? " "
                          : line.tokens.map((seg, idx) => (
                              <span key={idx} className={TOKEN_CLASS[seg.kind]}>
                                {seg.text}
                              </span>
                            ))}
                      </span>
                    </div>
                  ))}
                </div>
              )}
            </section>
          </div>
        </DialogPrimitive.Content>
      </DialogPrimitive.Portal>
    </DialogPrimitive.Root>
  );
}
