import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useLocation, useNavigate } from "@tanstack/react-router";
import { Copy, Download, FileText, HardDrive, HelpCircle, LayoutGrid, LayoutList, Link2, MessageSquare, Trash2, Upload } from "lucide-react";
import { useMemo, useRef, useState, type DragEvent, type FormEvent } from "react";
import { toast } from "sonner";
import { LoadMore, SearchInput, StatusBadge, TableSkeleton, Td, Th } from "@/components/common";
import { classifyFilePreview, fileOriginLabel, FilePreviewDrawer, FileTypeIcon, fileTypeShortLabel, storageDisplayName } from "@/components/files/file-preview-drawer";
import { PageHeader } from "@/components/layout/app-layout";
import { useMediaRetry } from "@/lib/media-retry";
import { ConfirmRowAction, MenuRow, RowMenu, shouldIgnoreRowClick } from "@/components/object-list";
import { Button } from "@/components/ui/button";
import { Dialog, DialogContent, DialogFooter, DialogHeader } from "@/components/ui/dialog";
import { EmptyState, LoadError, Spinner, Timestamp } from "@/components/ui/display";
import { Field, Input } from "@/components/ui/form";
import { DropdownMenuItem, DropdownMenuSeparator } from "@/components/ui/menu";
import { Progress } from "@/components/ui/progress";
import { adminStoragesQuery } from "@/lib/admin-queries";
import { client, errorMessage, unwrap, type FileItem, type Page as ListPage } from "@/lib/api";
import { useSession } from "@/lib/auth";
import { useChannels } from "@/lib/channels";
import { copyTextToClipboard } from "@/lib/clipboard";
import { browserDropFiles, chooseFiles, filesKey, uploadDropError, useFileDropHandles, useFileUpload } from "@/lib/file-upload";
import { shareableFileURL } from "@/lib/library";
import { compact, useNewestList } from "@/lib/query";
import { cn, formatBytes } from "@/lib/utils";
import { filesText } from "@/locales/files";
import { formatMessage } from "@/locales/format-message";
import { liveCopy } from "@/locales/operations-copy";
import { useLocale } from "@/locales/runtime";
import { shellText } from "@/locales/library";

type FileKindFilter = "all" | "image" | "video" | "audio" | "document" | "other";
type FilesViewMode = "list" | "grid";

const VIEW_STORAGE_KEY = "morning-files-view";

function isHashLikeFileName(name: string): boolean {
  const trimmed = name.trim();
  return (
    /^(?:file_)?[0-9a-f]{24,}(?:\.[a-z0-9]{1,8})?$/i.test(trimmed) ||
    /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}(?:\.[a-z0-9]{1,8})?$/i.test(trimmed)
  );
}

function localDateKey(iso: string | undefined): string {
  if (!iso) return "";
  const date = new Date(iso);
  if (Number.isNaN(date.getTime())) return "";
  const year = date.getFullYear();
  const month = String(date.getMonth() + 1).padStart(2, "0");
  const day = String(date.getDate()).padStart(2, "0");
  return `${year}-${month}-${day}`;
}

function formatDateGroupLabel(dateKey: string): string {
  if (!dateKey) return filesText.created;
  const now = new Date();
  const todayKey = localDateKey(now.toISOString());
  if (dateKey === todayKey) return filesText.today;
  const yesterday = new Date(now);
  yesterday.setDate(now.getDate() - 1);
  if (dateKey === localDateKey(yesterday.toISOString())) return filesText.yesterday;
  return dateKey;
}

function groupFilesByAddedDate(items: readonly FileItem[]): Array<{ key: string; label: string; items: FileItem[] }> {
  const sorted = [...items].sort((a, b) => {
    const ta = a.createdAt ? Date.parse(a.createdAt) : 0;
    const tb = b.createdAt ? Date.parse(b.createdAt) : 0;
    if (tb !== ta) return tb - ta;
    return (b.id ?? "").localeCompare(a.id ?? "");
  });
  const groups: Array<{ key: string; label: string; items: FileItem[] }> = [];
  for (const item of sorted) {
    const key = localDateKey(item.createdAt) || "unknown";
    const last = groups[groups.length - 1];
    if (last && last.key === key) {
      last.items.push(item);
    } else {
      groups.push({
        key,
        label: key === "unknown" ? filesText.created : formatDateGroupLabel(key),
        items: [item],
      });
    }
  }
  return groups;
}

function FileOriginIcon({ file, className }: { file: Pick<FileItem, "originKind" | "channelID">; className?: string }) {
  if (file.originKind === "channel" || file.channelID) {
    return <MessageSquare className={cn("size-3.5 shrink-0 text-muted-foreground", className)} aria-hidden />;
  }
  if (file.originKind === "local") {
    return <Upload className={cn("size-3.5 shrink-0 text-muted-foreground", className)} aria-hidden />;
  }
  return <HelpCircle className={cn("size-3.5 shrink-0 text-faint", className)} aria-hidden />;
}

function readInitialView(): FilesViewMode {
  try {
    return localStorage.getItem(VIEW_STORAGE_KEY) === "grid" ? "grid" : "list";
  } catch {
    return "list";
  }
}

function writeStoredView(mode: FilesViewMode) {
  try {
    localStorage.setItem(VIEW_STORAGE_KEY, mode);
  } catch {
    return;
  }
}

function ImageThumb({ file, size = "row" }: { file: FileItem; size?: "row" | "card" }) {
  const kind = classifyFilePreview(file);
  const showImage = file.status === "success" && !!file.id && (kind === "image" || kind === "svg");
  const href = showImage ? `/files/${encodeURIComponent(file.id!)}` : undefined;
  const retry = useMediaRetry(href);

  if (!showImage || retry.status === "failed" || retry.status === "offline") {
    if (size === "card") {
      return (
        <div className="flex size-full flex-col items-center justify-center gap-1.5 bg-muted/40">
          <FileTypeIcon file={file} className="size-7" />
          <span className="rounded-chip bg-background/80 px-1.5 py-0.5 text-[11px] font-medium whitespace-nowrap text-muted-foreground">
            {fileTypeShortLabel(file)}
          </span>
        </div>
      );
    }
    return <FileTypeIcon file={file} className="size-4 shrink-0" />;
  }

  if (size === "card") {
    return (
      <div ref={retry.ref} className="relative size-full bg-muted/40">
        {retry.src && (
          <img
            src={retry.src}
            alt=""
            referrerPolicy="no-referrer"
            onLoad={retry.onLoad}
            onError={retry.onError}
            className="size-full object-cover"
          />
        )}
      </div>
    );
  }

  return (
    <span ref={retry.ref} className="relative inline-flex size-7 shrink-0 items-center justify-center overflow-hidden rounded-chip border bg-muted/40">
      {retry.src ? (
        <img
          src={retry.src}
          alt=""
          referrerPolicy="no-referrer"
          onLoad={retry.onLoad}
          onError={retry.onError}
          className="size-full object-cover"
        />
      ) : (
        <FileTypeIcon file={file} className="size-3.5" />
      )}
    </span>
  );
}

function URLImportDialog({ open, onOpenChange }: { open: boolean; onOpenChange: (v: boolean) => void }) {
  const queryClient = useQueryClient();
  const [url, setURL] = useState("");
  const [name, setName] = useState("");
  const importURL = useMutation({
    mutationFn: () => unwrap<FileItem>(client.POST("/api/v1/fileaction/upload-by-url", { body: { url: url.trim(), name: name.trim() || undefined } })),
    onSuccess: () => {
      toast.success(liveCopy(() => filesText.downloadStartedTheFileCan));
      void queryClient.invalidateQueries({ queryKey: filesKey });
      setURL("");
      setName("");
      onOpenChange(false);
    },
    onError: (e) => toast.error(errorMessage(e)),
  });
  const submit = (e: FormEvent) => {
    e.preventDefault();
    importURL.mutate();
  };
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent>
        <DialogHeader title={filesText.importFromUrl} description={filesText.publicAddressesOnlyAFailed} />
        <form onSubmit={submit} className="grid gap-4">
          <Field label={filesText.url} required hint={filesText.onlyPublicHttpOrHttps}>
            {(p) => <Input {...p} type="url" required placeholder="https://example.com/report.pdf" value={url} onChange={(e) => setURL(e.target.value)} />}
          </Field>
          <Field label={filesText.fileName} hint={filesText.inferredFromTheAddressWhenEmpty}>
            {(p) => <Input {...p} value={name} onChange={(e) => setName(e.target.value)} />}
          </Field>
          <DialogFooter>
            <Button variant="outline" onClick={() => onOpenChange(false)}>
              {filesText.cancel}
            </Button>
            <Button type="submit" disabled={importURL.isPending || !/^https?:\/\//i.test(url.trim())}>
              {importURL.isPending && <Spinner className="size-4" />} {filesText.import}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  );
}

export default function FilesPage() {
  useLocale();
  const { isAdmin } = useSession();
  const routeLocation = useLocation();
  const nav = useNavigate();
  const queryClient = useQueryClient();
  const input = useRef<HTMLInputElement>(null);
  const { upload, isPending, progress, queue, cancel } = useFileUpload();
  const [importOpen, setImportOpen] = useState(false);
  const [dropError, setDropError] = useState<() => string>();
  const [dragDepth, setDragDepth] = useState(0);
  const [kind, setKind] = useState<FileKindFilter>("all");
  const [keyword, setKeyword] = useState("");
  const [viewMode, setViewMode] = useState<FilesViewMode>(readInitialView);
  const [selectedID, setSelectedID] = useState<string>();

  const urlParams = new URLSearchParams(routeLocation.searchStr);
  const rawSource = urlParams.get("source") ?? "";
  const sourceFilter: "local" | "channel" | "unknown" | undefined =
    rawSource === "local" || rawSource === "channel" || rawSource === "unknown"
      ? rawSource
      : undefined;
  const originChannelID = urlParams.get("originChannelID")?.trim() || undefined;

  const storages = useQuery({
    ...adminStoragesQuery(),
    enabled: isAdmin,
    staleTime: 60_000,
    retry: false,
  });
  const channels = useChannels();

  useFileDropHandles((detail) => {
    if (detail.error) {
      setDropError(() => () => uploadDropError(detail.error));
      return;
    }
    if (detail.files?.length) {
      setDropError(undefined);
      upload(detail.files);
    }
  });

  const trimmedKeyword = keyword.trim();
  const hasFilters = kind !== "all" || trimmedKeyword !== "" || Boolean(sourceFilter) || Boolean(originChannelID);
  const list = useNewestList<FileItem>(
    [...filesKey, kind, trimmedKeyword, sourceFilter ?? "", originChannelID ?? ""],
    (before) =>
      unwrap<ListPage<FileItem>>(
        client.GET("/api/v1/files", {
          params: {
            query: compact({
              before,
              limit: 100,
              keyword: trimmedKeyword || undefined,
              kind: kind === "all" ? undefined : kind,
              source: sourceFilter,
              originChannelID,
            }),
          },
        }),
      ),
    { refetchInterval: false },
  );

  const gridDateGroups = useMemo(() => groupFilesByAddedDate(list.items), [list.items]);

  const selectedFile = useMemo(
    () => (selectedID ? list.items.find((item) => item.id === selectedID) : undefined),
    [list.items, selectedID],
  );

  const choose = async () => {
    setDropError(undefined);
    upload(await chooseFiles(input.current));
  };

  const remove = async (id: string) => {
    await unwrap(client.DELETE("/api/v1/files/{id}", { params: { path: { id } } }));
    toast.success(liveCopy(() => filesText.fileDeleted));
    if (selectedID === id) setSelectedID(undefined);
    void queryClient.invalidateQueries({ queryKey: filesKey });
  };

  const copyText = async (value: string, success: () => string) => {
    try {
      await copyTextToClipboard(value);
      toast.success(liveCopy(success));
    } catch {
      toast.error(liveCopy(() => filesText.clipboardUnavailableCopyManually));
    }
  };

  const onDragEnter = (event: DragEvent) => {
    if (!event.dataTransfer.types.includes("Files")) return;
    event.preventDefault();
    setDragDepth((depth) => depth + 1);
  };

  const onDragOver = (event: DragEvent) => {
    if (!event.dataTransfer.types.includes("Files")) return;
    event.preventDefault();
  };

  const onDragLeave = (event: DragEvent) => {
    if (!event.dataTransfer.types.includes("Files")) return;
    event.preventDefault();
    setDragDepth((depth) => Math.max(0, depth - 1));
  };

  const onDrop = (event: DragEvent) => {
    event.preventDefault();
    setDragDepth(0);
    if (!event.dataTransfer.types.includes("Files")) return;
    try {
      const files = browserDropFiles(event.dataTransfer);
      if (files.length) {
        setDropError(undefined);
        upload(files);
      }
    } catch (error) {
      setDropError(() => () => errorMessage(error));
    }
  };

  const stepSelected = (direction: "previous" | "next") => {
    if (!selectedID) return;
    const idx = list.items.findIndex((item) => item.id === selectedID);
    if (idx < 0) return;
    const nextIdx = direction === "previous" ? idx - 1 : idx + 1;
    const target = list.items[nextIdx];
    if (target?.id) setSelectedID(target.id);
  };

  const kindOptions: { value: FileKindFilter; label: string }[] = [
    { value: "all", label: filesText.kindAll },
    { value: "image", label: filesText.kindImage },
    { value: "video", label: filesText.kindVideo },
    { value: "audio", label: filesText.kindAudio },
    { value: "document", label: filesText.kindDocument },
    { value: "other", label: filesText.kindOther },
  ];

  const isEmptyUnfiltered = list.isSuccess && !list.items.length && !hasFilters;
  const progressLabel = progress
    ? formatMessage(shellText("UploadProgress"), {
        name: progress.name,
        loaded: formatBytes(progress.loaded),
        total: formatBytes(progress.total),
      })
    : queue
      ? formatMessage(filesText.queueProgress, {
          current: Math.min(queue.completed + 1, queue.total),
          total: queue.total,
          name: queue.currentName,
        })
      : undefined;

  const progressValue = progress ? progress.loaded : queue ? queue.completed : 0;
  const progressMax = progress ? progress.total : queue ? Math.max(queue.total, 1) : 1;

  return (
    <div
      data-files-canvas=""
      data-page-content=""
      onDragEnter={onDragEnter}
      onDragOver={onDragOver}
      onDragLeave={onDragLeave}
      onDrop={onDrop}
      className="relative flex min-h-0 flex-1 flex-col overflow-hidden"
    >
      <PageHeader
        title={shellText("ShellFilesAttachments")}
        crumbs={[{ label: shellText("ShellLibrary"), link: { to: "/library" } }]}
        more={[
          { label: filesText.importFromUrl, icon: Link2, onClick: () => setImportOpen(true) },
          ...(isAdmin ? [{ label: filesText.storageSettings, icon: HardDrive, link: { to: "/admin/storage" as const } }] : []),
        ]}
      />

      <input
        ref={input}
        type="file"
        multiple
        hidden
        id="file-upload"
        onChange={(e) => {
          upload([...(e.target.files ?? [])]);
          e.target.value = "";
        }}
      />

      {dragDepth > 0 && (
        <div
          data-drop-overlay=""
          className="pointer-events-none absolute inset-2 z-40 flex flex-col items-center justify-center gap-2 rounded-dialog border-2 border-dashed border-primary bg-background/85 backdrop-blur-xs"
        >
          <Upload className="size-8 text-primary" aria-hidden />
          <p className="text-sm font-medium text-foreground">{filesText.dropToUpload}</p>
          <p className="text-xs text-muted-foreground">{filesText.upTo2GibShort}</p>
        </div>
      )}

      <div className="flex shrink-0 flex-wrap items-center gap-2 border-b px-3 py-2 sm:px-4">
        <div role="group" aria-label={filesText.type} className="inline-flex max-w-full items-center gap-0.5 overflow-x-auto rounded-control bg-seg-track p-0.5">
          {kindOptions.map((option) => (
            <button
              key={option.value}
              type="button"
              aria-pressed={kind === option.value}
              onClick={() => setKind(option.value)}
              className={cn(
                "h-7 rounded-[4px] px-2.5 text-xs font-medium whitespace-nowrap transition-colors outline-none focus-visible:ring-2 focus-visible:ring-ring",
                kind === option.value ? "bg-card text-foreground shadow-xs" : "text-muted-foreground hover:text-foreground",
              )}
            >
              {option.label}
            </button>
          ))}
        </div>

        <SearchInput
          value={keyword}
          onChange={setKeyword}
          placeholder={filesText.searchFiles}
          delay={200}
          className="min-w-44 flex-1 sm:max-w-72"
        />

        <div className="ml-auto flex shrink-0 items-center gap-2">
          {!list.isPending && !list.error && (() => {
            const totalFiles = list.total ?? list.items.length;
            return (
              <span data-files-count="" className="text-xs text-muted-foreground tabular whitespace-nowrap">
                {totalFiles === 1
                  ? filesText.fileCountOne
                  : formatMessage(filesText.fileCount, { count: totalFiles })}
              </span>
            );
          })()}
          <div className="inline-flex shrink-0 items-center rounded-control bg-seg-track p-0.5">
            <button
              type="button"
              aria-label={filesText.listView}
              title={filesText.listView}
              aria-pressed={viewMode === "list"}
              onClick={() => { setViewMode("list"); writeStoredView("list"); }}
              className={cn(
                "inline-flex size-7 items-center justify-center rounded-[4px] transition-colors outline-none focus-visible:ring-2 focus-visible:ring-ring",
                viewMode === "list" ? "bg-card text-foreground shadow-xs" : "text-muted-foreground hover:text-foreground",
              )}
            >
              <LayoutList className="size-3.5" aria-hidden />
            </button>
            <button
              type="button"
              aria-label={filesText.gridView}
              title={filesText.gridView}
              aria-pressed={viewMode === "grid"}
              onClick={() => { setViewMode("grid"); writeStoredView("grid"); }}
              className={cn(
                "inline-flex size-7 items-center justify-center rounded-[4px] transition-colors outline-none focus-visible:ring-2 focus-visible:ring-ring",
                viewMode === "grid" ? "bg-card text-foreground shadow-xs" : "text-muted-foreground hover:text-foreground",
              )}
            >
              <LayoutGrid className="size-3.5" aria-hidden />
            </button>
          </div>
          {!isEmptyUnfiltered && (
            <Button size="sm" disabled={isPending} onClick={choose} className="h-7 shrink-0 gap-1.5 px-2.5 text-xs">
              <Upload className="size-3.5" aria-hidden />
              {filesText.chooseFiles}
            </Button>
          )}
        </div>
      </div>

      {dropError && (
        <div className="shrink-0 border-b bg-destructive/5 px-4 py-2">
          <p role="alert" className="text-sm text-destructive">{dropError()}</p>
        </div>
      )}

      {(progress || queue) && progressLabel && (
        <div role="status" aria-label={filesText.uploadQueue} className="flex shrink-0 items-center gap-3 border-b bg-muted/30 px-4 py-2 text-sm">
          <span className="min-w-0 flex-1 truncate">{progressLabel}</span>
          <Progress aria-label={progressLabel} max={progressMax} value={progressValue} className="w-36 shrink-0" />
          <Button size="sm" variant="outline" className="shrink-0 whitespace-nowrap" onClick={cancel}>{shellText("CancelUpload")}</Button>
        </div>
      )}

      <div className="@container/files-canvas relative flex min-h-0 flex-1 overflow-hidden">
        <div className="flex min-h-0 min-w-0 flex-1 flex-col overflow-y-auto">
          {list.error ? (
            <div className="p-4">
              <LoadError resource="files" error={list.error} onRetry={list.retry} />
            </div>
          ) : list.isPending ? (
            <div className="@container/files-table overflow-x-auto">
              <table className="w-full border-collapse text-sm">
                <thead>
                  <tr>
                    <Th>{filesText.fileColumn}</Th>
                    <Th className="hidden @[520px]/files-table:table-cell">{filesText.source}</Th>
                    <Th className="hidden @[760px]/files-table:table-cell">{filesText.storage}</Th>
                    <Th className="text-right">{filesText.size}</Th>
                    <Th className="hidden @[640px]/files-table:table-cell text-right">{filesText.created}</Th>
                    <Th className="w-24" />
                  </tr>
                </thead>
                <tbody>
                  <TableSkeleton cols={6} />
                </tbody>
              </table>
            </div>
          ) : list.items.length === 0 ? (
            hasFilters ? (
              <EmptyState
                icon={<FileText />}
                title={filesText.noMatchingFiles}
                action={
                  <Button
                    size="sm"
                    variant="outline"
                    onClick={() => {
                      setKind("all");
                      setKeyword("");
                      if (sourceFilter || originChannelID) {
                        void nav({ href: "/uploads" });
                      }
                    }}
                  >
                    {filesText.clearFilters}
                  </Button>
                }
              />
            ) : (
              <EmptyState
                icon={<FileText />}
                title={filesText.noFiles}
                description={filesText.uploadedAndAiGeneratedFilesAppearHere}
                action={
                  <div className="flex flex-wrap items-center justify-center gap-2">
                    <Button size="sm" disabled={isPending} onClick={choose}><Upload />{filesText.chooseFiles}</Button>
                    <Button size="sm" variant="outline" onClick={() => setImportOpen(true)}><Link2 />{filesText.importFromUrl}</Button>
                  </div>
                }
              />
            )
          ) : viewMode === "grid" ? (
            <div className="space-y-5 p-3 sm:p-4">
              {gridDateGroups.map((group) => (
                <section key={group.key} data-file-date-group={group.key} className="space-y-2.5">
                  <h2 className="text-xs font-medium text-muted-foreground">{group.label}</h2>
                  <div className="grid grid-cols-2 gap-3 sm:grid-cols-3 lg:grid-cols-4 xl:grid-cols-5">
                    {group.items.map((f) => {
                      const active = selectedID === f.id;
                      const displayName = f.name || filesText.files;
                      const hashLike = isHashLikeFileName(displayName);
                      const originLabel = fileOriginLabel(f, channels.data);
                      return (
                        <button
                          key={f.id}
                          type="button"
                          data-file-card=""
                          data-file-id={f.id}
                          data-hash-name={hashLike ? "true" : undefined}
                          onClick={() => f.id && setSelectedID(f.id)}
                          aria-pressed={active}
                          className={cn(
                            "group flex flex-col overflow-hidden rounded-card p-1.5 text-left transition-colors outline-none hover:bg-hover/70 focus-visible:ring-2 focus-visible:ring-ring",
                            active && "bg-primary-soft/60 ring-1 ring-primary/40",
                          )}
                        >
                          <div className="aspect-[4/3] w-full overflow-hidden rounded-control bg-muted/35">
                            <ImageThumb file={f} size="card" />
                          </div>
                          <div className="grid gap-1 px-1 pt-2 pb-0.5">
                            <span
                              className={cn(
                                "truncate",
                                hashLike ? "font-mono text-xs text-muted-foreground" : "text-sm font-medium text-foreground",
                              )}
                              title={displayName}
                            >
                              {displayName}
                            </span>
                            <span className="flex items-center gap-1.5 text-xs whitespace-nowrap text-muted-foreground tabular">
                              <span className="inline-flex min-w-0 items-center gap-1 truncate" title={originLabel}>
                                <FileOriginIcon file={f} className="size-3" />
                                <span className="truncate">{originLabel}</span>
                              </span>
                              <span className="text-faint">·</span>
                              <span className="shrink-0">{formatBytes(f.size)}</span>
                              {f.status && f.status !== "success" && <StatusBadge status={f.status} />}
                            </span>
                          </div>
                        </button>
                      );
                    })}
                  </div>
                </section>
              ))}
            </div>
          ) : (
            <div className="@container/files-table overflow-x-auto">
              <table className="w-full border-collapse text-sm">
                <thead>
                  <tr>
                    <Th className="w-full min-w-[160px]">{filesText.fileColumn}</Th>
                    <Th className="hidden @[520px]/files-table:table-cell">{filesText.source}</Th>
                    <Th className="hidden @[760px]/files-table:table-cell">{filesText.storage}</Th>
                    <Th className="text-right">{filesText.size}</Th>
                    <Th className="hidden @[640px]/files-table:table-cell text-right">{filesText.created}</Th>
                    <Th className="w-28 text-right" />
                  </tr>
                </thead>
                <tbody>
                  {list.items.map((f) => {
                    const active = selectedID === f.id;
                    const displayName = f.name || filesText.files;
                    const hashLike = isHashLikeFileName(displayName);
                    const storageName = storageDisplayName(f.storageID, storages.data?.items);
                    const originLabel = fileOriginLabel(f, channels.data);
                    return (
                      <MenuRow
                        key={f.id}
                        data-file-id={f.id}
                        menu={!!f.id}
                        className={cn("h-10 cursor-pointer", active && "bg-active")}
                        onClick={(event) => {
                          if (!f.id || shouldIgnoreRowClick(event)) return;
                          setSelectedID(f.id);
                        }}
                      >
                        <Td className="max-w-0 py-1.5">
                          <div data-row-title className="flex min-w-0 items-center gap-2.5">
                            <ImageThumb file={f} size="row" />
                            <button
                              type="button"
                              onClick={() => f.id && setSelectedID(f.id)}
                              className={cn(
                                "min-w-0 truncate text-left hover:underline",
                                hashLike ? "font-mono text-xs text-muted-foreground" : "font-medium",
                              )}
                              title={displayName}
                            >
                              {displayName}
                            </button>
                            {f.status && f.status !== "success" && (
                              <span className="relative z-10 shrink-0 whitespace-nowrap">
                                <StatusBadge status={f.status} />
                              </span>
                            )}
                          </div>
                        </Td>
                        <Td className="hidden @[520px]/files-table:table-cell whitespace-nowrap py-1.5 text-xs text-muted-foreground">
                          <span className="inline-flex items-center gap-1.5">
                            <FileOriginIcon file={f} />
                            <span>{originLabel}</span>
                          </span>
                        </Td>
                        <Td className="hidden @[760px]/files-table:table-cell py-1.5 whitespace-nowrap text-muted-foreground">
                          {storageName}
                        </Td>
                        <Td className="py-1.5 text-right whitespace-nowrap text-muted-foreground tabular">
                          {formatBytes(f.size)}
                        </Td>
                        <Td className="hidden @[640px]/files-table:table-cell py-1.5 text-right whitespace-nowrap text-faint tabular">
                          <Timestamp value={f.createdAt} />
                        </Td>
                        <Td className="py-1.5 text-right whitespace-nowrap">
                          <div className="relative z-10 inline-flex items-center justify-end gap-0.5">
                            {f.ref && (
                              <Button
                                variant="ghost"
                                size="icon-sm"
                                aria-label={filesText.copyRef}
                                title={filesText.copyRef}
                                className="[@media(hover:hover)_and_(min-width:900px)]:opacity-0 group-hover:opacity-100 group-focus-within:opacity-100"
                                onClick={() => void copyText(f.ref!, () => filesText.refCopied)}
                              >
                                <Copy />
                              </Button>
                            )}
                            {f.status === "success" && f.id && (
                              <Button asChild variant="ghost" size="icon-sm" className="[@media(hover:hover)_and_(min-width:900px)]:opacity-0 group-hover:opacity-100 group-focus-within:opacity-100">
                                <a
                                  href={`/files/${encodeURIComponent(f.id)}`}
                                  download={displayName}
                                  aria-label={formatMessage(filesText.download, { name: displayName })}
                                  title={formatMessage(filesText.download, { name: displayName })}
                                >
                                  <Download />
                                </a>
                              </Button>
                            )}
                            {f.id && (
                              <RowMenu name={displayName}>
                                {f.ref && (
                                  <DropdownMenuItem onSelect={() => void copyText(f.ref!, () => filesText.refCopied)}>
                                    <Copy />{filesText.copyRef}
                                  </DropdownMenuItem>
                                )}
                                <DropdownMenuItem onSelect={() => { if (f.id) void copyText(shareableFileURL(f.id), () => filesText.copied); }}>
                                  <Link2 />{filesText.copyDownloadLink}
                                </DropdownMenuItem>
                                {f.status === "success" && (
                                  <DropdownMenuItem asChild>
                                    <a href={`/files/${encodeURIComponent(f.id)}`} download={displayName}>
                                      <Download />{filesText.downloadFile}
                                    </a>
                                  </DropdownMenuItem>
                                )}
                                <DropdownMenuSeparator />
                                <ConfirmRowAction
                                  title={formatMessage(filesText.deleteFile, { name: displayName })}
                                  description={filesText.messagesAndRecordsThatReference}
                                  confirmLabel={filesText.delete}
                                  onConfirm={() => remove(f.id!)}
                                >
                                  <Trash2 />{filesText.deleteMenu}
                                </ConfirmRowAction>
                              </RowMenu>
                            )}
                          </div>
                        </Td>
                      </MenuRow>
                    );
                  })}
                </tbody>
              </table>
            </div>
          )}

          {!list.error && list.items.length > 0 && (
            <div className="px-3 py-1 sm:px-4">
              <LoadMore
                hasNextPage={list.hasNextPage}
                isFetchingNextPage={list.isFetchingNextPage}
                fetchNextPage={list.fetchNextPage}
                count={list.items.length}
                total={list.total}
              />
            </div>
          )}
        </div>

        {selectedFile && (
          <FilePreviewDrawer
            file={selectedFile}
            storages={storages.data?.items}
            channels={channels.data}
            onClose={() => setSelectedID(undefined)}
            onDelete={remove}
            onStep={stepSelected}
          />
        )}
      </div>

      <URLImportDialog open={importOpen} onOpenChange={setImportOpen} />
    </div>
  );
}
