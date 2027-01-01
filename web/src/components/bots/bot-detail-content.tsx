import { useQueries, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import {
  AlertCircle,
  AlertTriangle,
  Ban,
  CheckCircle2,
  ChevronRight,
  Clock,
  FileText,
  Folder,
  Loader2,
  Lock,
  PauseCircle,
  Pencil,
  Plus,
  Puzzle,
  Server,
} from "lucide-react";
import { useEffect, useMemo, useRef, useState } from "react";
import { toast } from "sonner";
import { BotAvatar } from "@/components/bots/bot-avatar";
import Markdown from "@/components/markdown";
import { ModelSelect } from "@/components/pickers";
import { PromptInput } from "@/components/prompt-input";
import { Button } from "@/components/ui/button";
import { useNotifyDirty } from "@/components/ui/dirty-leave-guard";
import { Badge, LoadError, Skeleton } from "@/components/ui/display";
import {
  ApiError,
  client,
  errorMessage,
  isPlainObject,
  unwrap,
  type Automation,
  type Bot,
  type MCPServer,
  type MCPServerDetail,
  type Run,
  type RunsResp,
} from "@/lib/api";
import { normalizePermissionMode, permissionModeLabel } from "@/lib/automations";
import {
  classifyBoundToolStatus,
  effectiveMCPToolMode,
  mcpServerDetailQuery,
  mcpServersQuery,
  serverAllowsResourceBinding,
} from "@/lib/mcp";
import { modShortcut } from "@/lib/platform";
import { formatPromptPlainText } from "@/lib/prompt-mentions";
import {
  botKeys,
  botLibraryDir,
  botSoulPath,
  formatBotSoulDisplayPath,
  useBotSoul,
  type BotDisableResp,
  type BotReferenceConflict,
  type BotSoulResult,
} from "@/lib/bots";
import { displayRunTitle, runKeys } from "@/lib/runs";
import { formatSchedule } from "@/lib/schedule";
import { formatDateTime, formatRelative } from "@/lib/utils";
import {
  basename,
  binding,
  missingResource,
  readNode,
  requestID as newRequestID,
  type Receipt,
  type LibraryNode,
} from "@/lib/library";
import { formatMessage } from "@/locales/format-message";
import { mcpText } from "@/locales/mcp";
import { liveCopy } from "@/locales/operations-copy";
import { pt } from "@/locales/plugins";
import { useLocale } from "@/locales/runtime";
import { shared } from "@/locales/shared";
import { workbenchText } from "@/locales/workbench";

type SoulSaveError =
  | { key: "botsSoulLoadRemoteFirstErr" | "botsSoulSaveFailedErr"; message?: string }
  | { message: string }
  | null;

function buildDefaultSoulContent(bot: Bot): string {
  return `## ${bot.name}\n${bot.description || workbenchText.botsSoulDefaultBody}\n\n- ${workbenchText.botsSoulDefaultBullet1}\n- ${workbenchText.botsSoulDefaultBullet2}\n`;
}

export function formatBotDisableToast(resp: BotDisableResp): string {
  const totalCanceled =
    (resp.canceledRuns ?? 0) +
    (resp.canceledQueuedRuns ?? 0) +
    (resp.canceledEvents ?? 0) +
    (resp.canceledOutboxTargets ?? 0) +
    (resp.canceledPendingActions ?? 0) +
    (resp.canceledChatApprovals ?? 0);
  if (totalCanceled === 0) {
    return formatMessage(workbenchText.botsDisabledNoCanceledToast, { name: resp.bot.name });
  }
  return formatMessage(workbenchText.botsDisabledWithCanceledToast, {
    name: resp.bot.name,
    count: totalCanceled,
  });
}

export function extractBotReferenceConflict(err: unknown): BotReferenceConflict | null {
  if (!(err instanceof ApiError) || err.status !== 409 || !isPlainObject(err.data)) return null;
  const automationIDs = Array.isArray(err.data.automationIDs)
    ? err.data.automationIDs.filter((v): v is string => typeof v === "string")
    : [];
  const chatSessionIDs = Array.isArray(err.data.chatSessionIDs)
    ? err.data.chatSessionIDs.filter((v): v is string => typeof v === "string")
    : [];
  if (automationIDs.length === 0 && chatSessionIDs.length === 0) return null;
  return { automationIDs, chatSessionIDs };
}

function isEtagConflictError(err: unknown): boolean {
  if (err instanceof ApiError) {
    if (err.status === 409) return true;
    const data = err.data;
    if (isPlainObject(data)) {
      if (data.code === "etag_conflict") return true;
      if (isPlainObject(data.error) && data.error.code === "etag_conflict") return true;
      if (
        Array.isArray(data.items) &&
        data.items.some((it) => isPlainObject(it) && isPlainObject(it.error) && it.error.code === "etag_conflict")
      ) {
        return true;
      }
    }
  }
  return false;
}

function isReceiptEtagConflict(receipt?: Receipt): boolean {
  if (!receipt || receipt.status === "committed") return false;
  if (receipt.error?.code === "etag_conflict") return true;
  return Boolean(receipt.items?.some((item) => item.error?.code === "etag_conflict"));
}

function RulePermissionBadge({ mode }: { mode?: string }) {
  const normalized = normalizePermissionMode(mode);
  const tone = normalized === "full_access" ? "warning" : normalized === "read_only" ? "neutral" : "primary";
  return (
    <Badge tone={tone} className="shrink-0 px-2 py-0 text-[11px] whitespace-nowrap">
      {permissionModeLabel(normalized)}
    </Badge>
  );
}

function RecentRunIcon({ status }: { status?: string }) {
  if (status === "running" || status === "claimed") {
    return <Loader2 className="size-[15px] shrink-0 animate-spin text-primary" aria-hidden />;
  }
  if (status === "queued" || status === "pending" || status === "scheduled") {
    return <Clock className="size-[15px] shrink-0 text-primary" aria-hidden />;
  }
  if (status === "failed" || status === "partial" || status === "evicted" || status === "interrupted") {
    return <AlertCircle className="size-[15px] shrink-0 text-destructive" aria-hidden />;
  }
  if (status === "canceled") {
    return <Ban className="size-[15px] shrink-0 text-muted-foreground" aria-hidden />;
  }
  return <CheckCircle2 className="size-[15px] shrink-0 text-success" aria-hidden />;
}

function BotSoulCard({
  bot,
  onDirtyChange,
  onEditingChange,
}: {
  bot: Bot;
  onDirtyChange?: (dirty: boolean) => void;
  onEditingChange?: (editing: boolean) => void;
}) {
  useLocale();
  const queryClient = useQueryClient();
  const isPluginBot = Boolean(bot.ownerPlugin);
  const soulPath = botSoulPath(bot);
  const dirDisplay = isPluginBot ? "" : formatBotSoulDisplayPath(botLibraryDir(bot));

  const [editing, setEditing] = useState(false);
  const [draft, setDraft] = useState("");
  const [savedContent, setSavedContent] = useState("");
  const [currentNode, setCurrentNode] = useState<LibraryNode | null>(null);
  const [isMissing, setIsMissing] = useState(false);
  const [etagConflict, setEtagConflict] = useState(false);
  const [conflictRemoteNode, setConflictRemoteNode] = useState<LibraryNode | null>(null);
  const [saveError, setSaveError] = useState<SoulSaveError>(null);
  const [saving, setSaving] = useState(false);
  const [lastSavedAt, setLastSavedAt] = useState<string | null>(null);
  const [syncedStamp, setSyncedStamp] = useState("");

  const soulQuery = useBotSoul(soulPath, !isPluginBot);

  const nextStamp = soulQuery.data
    ? `${soulPath}|${soulQuery.dataUpdatedAt}|${soulQuery.data.missing ? "missing" : soulQuery.data.etag}`
    : "";
  if (soulQuery.data && nextStamp !== syncedStamp) {
    const pathChanged = !syncedStamp.startsWith(`${soulPath}|`);
    if (pathChanged || (!etagConflict && !editing && draft === savedContent)) {
      setSyncedStamp(nextStamp);
      if (soulQuery.data.missing) {
        setIsMissing(true);
        setCurrentNode(null);
        setDraft("");
        setSavedContent("");
      } else {
        const content = soulQuery.data.content;
        setIsMissing(false);
        setCurrentNode(soulQuery.data.node);
        setDraft(content);
        setSavedContent(content);
      }
      setEtagConflict(false);
      setConflictRemoteNode(null);
      setSaveError(null);
    }
  }

  const dirty = editing && !isMissing && draft !== savedContent;
  useNotifyDirty(dirty, onDirtyChange);

  useEffect(() => {
    onEditingChange?.(editing);
  }, [editing, onEditingChange]);

  const fetchLatestRemoteNode = async (): Promise<LibraryNode | null> => {
    try {
      const fresh = await readNode({ path: soulPath });
      setConflictRemoteNode(fresh);
      return fresh;
    } catch (err) {
      setSaveError({ message: errorMessage(err) });
      return null;
    }
  };

  const initSoul = async () => {
    setSaving(true);
    setSaveError(null);
    setEtagConflict(false);
    setConflictRemoteNode(null);
    const initialContent = buildDefaultSoulContent(bot);
    try {
      const receipt = await unwrap<Receipt>(
        client.PUT("/api/v1/library/files", {
          body: {
            requestID: newRequestID(),
            path: soulPath,
            kind: "document",
            content: initialContent,
            ifNoneMatch: "*",
          },
        }),
      );
      if (isReceiptEtagConflict(receipt)) {
        setEtagConflict(true);
        await fetchLatestRemoteNode();
        return;
      }
      toast.success(liveCopy(() => formatMessage(workbenchText.botsSoulInitToast, { path: soulPath })));
      const fresh = await readNode({ path: soulPath });
      const freshContent = fresh.content ?? initialContent;
      setIsMissing(false);
      setCurrentNode(fresh);
      setDraft(freshContent);
      setSavedContent(freshContent);
      setLastSavedAt(new Date().toISOString());
      queryClient.setQueryData<BotSoulResult>(botKeys.soul(soulPath), {
        missing: false,
        node: fresh,
        content: freshContent,
        etag: fresh.etag ?? "",
      });
      void queryClient.invalidateQueries({ queryKey: botKeys.subtree(botLibraryDir(bot)) });
    } catch (err) {
      if (isEtagConflictError(err)) {
        setEtagConflict(true);
        await fetchLatestRemoteNode();
      } else {
        setSaveError({ message: errorMessage(err) });
      }
    } finally {
      setSaving(false);
    }
  };

  const draftRef = useRef(draft);
  draftRef.current = draft;

  const saveSoulRef = useRef<(overwriteRemote?: boolean) => Promise<void>>(async () => {});

  const saveSoul = async (overwriteRemote = false) => {
    if (saving) return;
    const submittedDraft = draftRef.current;
    setSaving(true);
    setSaveError(null);
    try {
      let targetNode = overwriteRemote ? conflictRemoteNode : currentNode;
      if (!targetNode?.id || !targetNode.etag) {
        targetNode = await readNode({ path: soulPath });
        if (overwriteRemote) {
          setConflictRemoteNode(targetNode);
        } else {
          setCurrentNode(targetNode);
        }
      }
      const receipt = await unwrap<Receipt>(
        client.PUT("/api/v1/library/files", {
          body: {
            requestID: newRequestID(),
            ref: binding(targetNode),
            ifMatch: targetNode.etag!,
            content: submittedDraft,
          },
        }),
      );
      if (isReceiptEtagConflict(receipt)) {
        setEtagConflict(true);
        await fetchLatestRemoteNode();
        return;
      }
      if (receipt.status && receipt.status !== "committed") {
        setSaveError({ key: "botsSoulSaveFailedErr", message: receipt.error?.message });
        return;
      }
      const nextETag = receipt.items?.[0]?.etag || targetNode.etag || "";
      const nextNode = { ...targetNode, etag: nextETag, content: submittedDraft };
      setCurrentNode(nextNode);
      setSavedContent(submittedDraft);
      setEtagConflict(false);
      setConflictRemoteNode(null);
      if (draftRef.current === submittedDraft) {
        setEditing(false);
      }
      setLastSavedAt(new Date().toISOString());
      toast.success(liveCopy(() => workbenchText.botsSoulSavedToast));
      queryClient.setQueryData<BotSoulResult>(botKeys.soul(soulPath), {
        missing: false,
        node: nextNode,
        content: submittedDraft,
        etag: nextETag,
      });
    } catch (err) {
      if (isEtagConflictError(err)) {
        setEtagConflict(true);
        await fetchLatestRemoteNode();
      } else {
        setSaveError({ message: errorMessage(err) });
      }
    } finally {
      setSaving(false);
    }
  };
  saveSoulRef.current = saveSoul;

  useEffect(() => {
    if (!editing) return;
    const onKeyDown = (event: KeyboardEvent) => {
      if ((event.metaKey || event.ctrlKey) && event.key.toLowerCase() === "s" && !event.altKey && !event.shiftKey) {
        if (document.querySelector('[role="dialog"], [role="alertdialog"]')) return;
        event.preventDefault();
        void saveSoulRef.current(false);
      }
    };
    window.addEventListener("keydown", onKeyDown);
    return () => window.removeEventListener("keydown", onKeyDown);
  }, [editing]);

  const loadLatestAndDiscard = async () => {
    setSaving(true);
    setSaveError(null);
    try {
      const fresh = await readNode({ path: soulPath });
      const freshContent = fresh.content ?? "";
      setCurrentNode(fresh);
      setIsMissing(false);
      setDraft(freshContent);
      setSavedContent(freshContent);
      setEtagConflict(false);
      setConflictRemoteNode(null);
      setEditing(false);
      queryClient.setQueryData<BotSoulResult>(botKeys.soul(soulPath), {
        missing: false,
        node: fresh,
        content: freshContent,
        etag: fresh.etag ?? "",
      });
      toast.success(liveCopy(() => workbenchText.botsSoulLoadedLatestToast));
    } catch (err) {
      setSaveError({ message: errorMessage(err) });
    } finally {
      setSaving(false);
    }
  };

  const cancelEditing = () => {
    setDraft(savedContent);
    setEditing(false);
    setEtagConflict(false);
    setConflictRemoteNode(null);
    setSaveError(null);
  };

  const startEditing = () => {
    setDraft(savedContent);
    setEditing(true);
    setSaveError(null);
  };

  const statusText = saving
    ? workbenchText.botsSoulStatusSaving
    : dirty
      ? workbenchText.botsSoulStatusUnsaved
      : lastSavedAt
        ? formatMessage(workbenchText.botsSoulStatusSavedAt, { time: formatRelative(lastSavedAt) })
        : workbenchText.botsSoulStatusSaved;

  const resolvedSaveError = saveError
    ? "key" in saveError
      ? saveError.message || workbenchText[saveError.key]
      : saveError.message
    : "";

  return (
    <section
      aria-label={workbenchText.botsSoulEditorAria}
      data-bot-soul-editor=""
      className="rounded-lg border border-border-subtle bg-background"
    >
      <div className="flex items-center gap-2 rounded-t-[7px] border-b border-border-subtle bg-sidebar/60 py-[9px] pr-3 pl-3.5">
        <FileText className="size-[15px] shrink-0 text-muted-foreground" aria-hidden />
        <span className="shrink-0 font-mono text-[12.5px] font-semibold text-foreground">SOUL</span>
        <span className="min-w-0 flex-1 truncate text-xs text-muted-foreground">
          {isPluginBot
            ? formatMessage(pt("ProvidedBy"), { name: bot.ownerPlugin || "" })
            : dirDisplay
              ? `${dirDisplay} · ${statusText}`
              : statusText}
        </span>

        {isPluginBot ? (
          <span
            title={formatMessage(pt("ProvidedBy"), { name: bot.ownerPlugin || "" })}
            className="inline-flex shrink-0 items-center text-muted-foreground"
          >
            <Lock className="size-3.5" aria-hidden />
          </span>
        ) : !isMissing && !soulQuery.isPending && !soulQuery.error && (
          editing ? (
            <div className="flex shrink-0 items-center gap-1.5">
              <Button
                type="button"
                size="sm"
                variant="ghost"
                className="h-[26px] px-2.5 text-[12.5px]"
                disabled={saving}
                onClick={cancelEditing}
              >
                {shared.cancel}
              </Button>
              <Button
                type="button"
                size="sm"
                className="h-[26px] gap-1.5 px-2.5 text-[12.5px]"
                loading={saving}
                disabled={saving}
                onClick={() => void saveSoul(false)}
              >
                <span>{workbenchText.botsSaveBtn}</span>
                <kbd
                  aria-hidden
                  className="rounded-chip bg-primary-foreground/15 px-1 py-0.5 font-mono text-[10px] leading-none opacity-85"
                >
                  {modShortcut("S")}
                </kbd>
              </Button>
            </div>
          ) : (
            <Button
              type="button"
              size="sm"
              variant="ghost"
              className="h-[26px] shrink-0 gap-1.5 px-2.5 text-[12.5px] text-sidebar-foreground hover:text-foreground"
              onClick={startEditing}
            >
              <Pencil className="size-3.5" aria-hidden />
              <span>{workbenchText.botsSoulEditBtn}</span>
            </Button>
          )
        )}
      </div>

      {etagConflict && (
        <div
          role="alert"
          data-soul-etag-conflict=""
          className="flex flex-wrap items-center justify-between gap-2 border-b border-warning/30 bg-warning-soft px-3.5 py-2.5 text-xs text-foreground"
        >
          <span className="font-medium text-warning">{workbenchText.botsSoulConflictSimple}</span>
          <div className="flex items-center gap-1.5">
            <Button
              type="button"
              size="sm"
              variant="outline"
              className="h-7 px-2.5 text-xs"
              disabled={saving}
              onClick={() => void loadLatestAndDiscard()}
            >
              {workbenchText.botsSoulLoadLatestBtn}
            </Button>
            <Button
              type="button"
              size="sm"
              className="h-7 px-2.5 text-xs"
              loading={saving}
              disabled={saving}
              onClick={() => void saveSoul(true)}
            >
              {workbenchText.botsSoulSaveAnywayBtn}
            </Button>
          </div>
        </div>
      )}

      {resolvedSaveError && (
        <p role="alert" className="border-b border-destructive/20 bg-destructive-soft px-3.5 py-2 text-xs text-destructive">
          {resolvedSaveError}
        </p>
      )}

      {isPluginBot ? (
        <div data-bot-soul-preview="" className="px-[18px] py-3.5 text-[13px] leading-relaxed">
          {(bot.soul ?? "").trim() ? (
            <Markdown text={bot.soul ?? ""} variant="prose" />
          ) : (
            <p className="text-muted-foreground">{workbenchText.botsSoulEmptyDoc}</p>
          )}
        </div>
      ) : soulQuery.isPending ? (
        <div className="p-4">
          <Skeleton className="h-32" />
        </div>
      ) : soulQuery.error ? (
        <div className="p-4">
          <LoadError resource="document" error={soulQuery.error} onRetry={() => void soulQuery.refetch()} />
        </div>
      ) : isMissing ? (
        <div className="flex flex-wrap items-center justify-between gap-3 px-[18px] py-4 text-[12.5px]">
          <span className="text-muted-foreground">{workbenchText.botsSoulMissingText}</span>
          <Button type="button" size="sm" loading={saving} onClick={() => void initSoul()}>
            <Plus className="size-3.5" aria-hidden />
            <span>{workbenchText.botsSoulCreateBtn}</span>
          </Button>
        </div>
      ) : editing ? (
        <PromptInput
          autoFocus
          ariaLabel={workbenchText.botsSoulContentAria}
          disabled={saving}
          className="rounded-none border-0 bg-transparent focus-within:border-0"
          editorClassName="min-h-[280px] px-[18px] py-3.5 font-mono text-[12.5px] leading-[1.7] disabled:cursor-wait"
          value={draft}
          onChange={(nextValue) => {
            if (saving) return;
            setDraft(nextValue);
            setSaveError(null);
          }}
        />
      ) : (
        <div data-bot-soul-preview="" className="px-[18px] py-3.5 text-[13px] leading-relaxed">
          {savedContent.trim() ? (
            <Markdown text={savedContent} variant="prose" />
          ) : (
            <p className="text-muted-foreground">{workbenchText.botsSoulEmptyDoc}</p>
          )}
        </div>
      )}
    </section>
  );
}

function BotMCPSection({ bot }: { bot: Bot }) {
  const locale = useLocale();
  const zh = locale === "zh-Hans";
  const bindings = bot.mcpBindings ?? [];

  const serversQuery = useQuery(mcpServersQuery());
  const servers = useMemo(() => serversQuery.data ?? [], [serversQuery.data]);
  const serversByID = useMemo(() => new Map(servers.map((s) => [s.id, s] as const)), [servers]);

  const detailServerIDs = useMemo(() => {
    const ids = new Set<string>();
    for (const item of bindings) {
      if (serversByID.has(item.serverID)) ids.add(item.serverID);
    }
    for (const server of servers) {
      if (server.mode === "disabled" || !server.lastSyncedAt) continue;
      if (server.mode === "enabled" || server.toolOverrideCount > 0) {
        ids.add(server.id);
      }
    }
    return [...ids];
  }, [bindings, servers, serversByID]);

  const detailQueries = useQueries({
    queries: detailServerIDs.map((id) => mcpServerDetailQuery(id)),
  });

  const serverDetails = useMemo(() => {
    const map = new Map<string, MCPServerDetail>();
    for (let i = 0; i < detailServerIDs.length; i += 1) {
      const detail = detailQueries[i]?.data;
      if (detail) map.set(detailServerIDs[i], detail);
    }
    return map;
  }, [detailServerIDs, detailQueries]);

  const globalOnServers = useMemo(() => {
    const list: Array<{ server: MCPServer; enabledCount: number; hasResources: boolean }> = [];
    for (const server of servers) {
      if (server.mode === "disabled" || !server.lastSyncedAt) continue;
      const detail = serverDetails.get(server.id);
      let enabledCount = 0;
      if (detail) {
        for (const tool of detail.tools) {
          const eff = effectiveMCPToolMode(detail.mode, tool.overrideMode || detail.toolModes?.[tool.name]);
          if (eff === "enabled") enabledCount += 1;
        }
      } else if (server.mode === "enabled") {
        enabledCount = Math.max(0, server.toolCount - server.onDemandToolCount);
      }
      const hasResources = server.mode === "enabled" && server.resourcesSupported;
      if (enabledCount > 0 || hasResources) {
        list.push({ server, enabledCount, hasResources });
      }
    }
    return list;
  }, [servers, serverDetails]);

  return (
    <section
      aria-label={mcpText.externalToolsTitle}
      data-bot-mcp-section=""
      className="flex min-w-0 flex-col gap-3 rounded-lg border border-border-subtle bg-background p-4"
    >
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex items-center gap-2">
          <Server className="size-4 shrink-0 text-muted-foreground" aria-hidden />
          <h2 className="text-xs font-semibold text-foreground">{mcpText.externalToolsTitle}</h2>
        </div>
        <Button type="button" variant="outline" size="sm" asChild>
          <Link to="/bots/$botID/mcp" params={{ botID: bot.id }}>
            <span>{mcpText.manageBindings}</span>
            <ChevronRight className="size-3.5" aria-hidden />
          </Link>
        </Button>
      </div>

      {globalOnServers.length > 0 && (
        <div className="grid gap-1.5" data-bot-mcp-global-summary="">
          <div className="flex items-baseline justify-between gap-2 text-xs">
            <span className="font-medium text-foreground">
              {zh ? "所有 Bot 可用" : "Available to all Bots"}
            </span>
            <span className="text-[11px] text-muted-foreground">
              {zh ? "不需要绑定" : "No binding needed"}
            </span>
          </div>
          <div className="flex flex-wrap gap-1.5">
            {globalOnServers.map(({ server, enabledCount, hasResources }) => (
              <Link
                key={server.id}
                to="/ai/mcp/$serverID"
                params={{ serverID: server.id }}
                className="inline-flex items-center gap-1.5 rounded-control border border-border-subtle bg-sidebar/60 px-2.5 py-1 text-xs transition-colors hover:bg-hover"
              >
                <span className="font-medium text-foreground">{server.name}</span>
                <span className="text-muted-foreground tabular">
                  {formatMessage(mcpText.toolsCount, { count: enabledCount })}
                </span>
                {hasResources && (
                  <span className="text-muted-foreground">· {mcpText.summaryResourceCapableBadge}</span>
                )}
              </Link>
            ))}
          </div>
        </div>
      )}

      <div className="grid gap-2" data-bot-mcp-bindings-summary="">
        <span className="text-xs font-medium text-foreground">
          {zh ? "只给这个 Bot 的按需工具" : "Only for this Bot"}
        </span>

        {bindings.length === 0 ? (
          <p className="text-xs text-muted-foreground">{mcpText.bindingEmptyPlaceholder}</p>
        ) : (
          <div className="divide-y divide-border-subtle overflow-hidden rounded-control border border-border-subtle">
            {bindings.map((bindingItem) => {
              const server = serversByID.get(bindingItem.serverID);
              const detail = serverDetails.get(bindingItem.serverID);
              const isMissing = serversQuery.isSuccess && !server;
              const isOff = Boolean(server && server.mode === "disabled");
              const isUnsynced = Boolean(server && !server.lastSyncedAt);
              const allowsRes = Boolean(server && serverAllowsResourceBinding(server));

              let staleCount = 0;
              let maybeStaleCount = 0;
              let disabledCount = 0;
              let enabledCount = 0;
              if (!bindingItem.allTools && detail && detail.lastSyncedAt) {
                for (const toolName of bindingItem.tools ?? []) {
                  const st = classifyBoundToolStatus(detail, toolName);
                  if (st === "stale") staleCount += 1;
                  else if (st === "maybe_stale") maybeStaleCount += 1;
                  else if (st === "disabled") disabledCount += 1;
                  else if (st === "enabled") enabledCount += 1;
                }
              }

              const scopeLabel = bindingItem.allTools
                ? allowsRes
                  ? mcpText.detailRefAllToolsAndResources
                  : mcpText.detailRefAllTools
                : formatMessage(mcpText.detailRefSelectedTools, { count: bindingItem.tools?.length ?? 0 });

              const previewTools = bindingItem.allTools ? [] : (bindingItem.tools ?? []).slice(0, 4);
              const extraToolCount = bindingItem.allTools
                ? 0
                : Math.max(0, (bindingItem.tools?.length ?? 0) - previewTools.length);

              return (
                <div
                  key={bindingItem.serverID}
                  data-bot-mcp-binding={bindingItem.serverID}
                  className="grid gap-1.5 px-3 py-2.5 text-xs"
                >
                  <div className="flex flex-wrap items-center justify-between gap-2">
                    <div className="flex min-w-0 flex-wrap items-center gap-1.5">
                      {server ? (
                        <Link
                          to="/ai/mcp/$serverID"
                          params={{ serverID: server.id }}
                          className="truncate font-medium text-foreground hover:text-primary hover:underline"
                        >
                          {server.name}
                        </Link>
                      ) : (
                        <span className="truncate font-mono font-medium text-foreground">
                          {bindingItem.serverID}
                        </span>
                      )}
                      {server?.slug && (
                        <span className="rounded-chip bg-muted px-1.5 py-0.5 font-mono text-[11px] text-muted-foreground">
                          {server.slug}
                        </span>
                      )}
                    </div>
                    <Badge tone="neutral">{scopeLabel}</Badge>
                  </div>

                  {previewTools.length > 0 && (
                    <div className="flex flex-wrap items-center gap-1">
                      {previewTools.map((toolName) => (
                        <code
                          key={toolName}
                          className="rounded bg-muted px-1.5 py-0.5 font-mono text-[11px] text-foreground"
                        >
                          {toolName}
                        </code>
                      ))}
                      {extraToolCount > 0 && (
                        <span className="text-[11px] text-muted-foreground">+{extraToolCount}</span>
                      )}
                    </div>
                  )}

                  {isMissing && (
                    <div className="flex items-center gap-1.5 text-warning">
                      <AlertTriangle className="size-3.5 shrink-0" aria-hidden />
                      <span>{mcpText.bindingServerMissingNotice}</span>
                    </div>
                  )}

                  {isOff && (
                    <p className="text-muted-foreground">{mcpText.bindingServerDisabledNotice}</p>
                  )}

                  {!isMissing && isUnsynced && (
                    <p className="text-muted-foreground">{mcpText.bindingServerUnsyncedNotice}</p>
                  )}

                  {(staleCount > 0 || maybeStaleCount > 0 || disabledCount > 0 || enabledCount > 0) && (
                    <div className="flex flex-wrap items-center gap-2">
                      {staleCount > 0 && (
                        <Badge tone="warning" className="gap-1">
                          <AlertTriangle className="size-3 shrink-0" aria-hidden />
                          <span>
                            {zh
                              ? `${staleCount} 个工具${mcpText.toolStatusStale}`
                              : `${staleCount} ${mcpText.toolStatusStale}`}
                          </span>
                        </Badge>
                      )}
                      {maybeStaleCount > 0 && (
                        <Badge tone="warning" className="gap-1">
                          <AlertTriangle className="size-3 shrink-0" aria-hidden />
                          <span>
                            {zh
                              ? `${maybeStaleCount} 个工具${mcpText.toolStatusMaybeStale}`
                              : `${maybeStaleCount} ${mcpText.toolStatusMaybeStale}`}
                          </span>
                        </Badge>
                      )}
                      {disabledCount > 0 && (
                        <span className="text-muted-foreground">
                          {zh
                            ? `${disabledCount} 个${mcpText.toolStatusDisabledOnServer}`
                            : `${disabledCount} ${mcpText.toolStatusDisabledOnServer}`}
                        </span>
                      )}
                      {enabledCount > 0 && (
                        <span className="text-muted-foreground">
                          {zh
                            ? `${enabledCount} 个已全局开启`
                            : `${enabledCount} globally on`}
                        </span>
                      )}
                      <Link
                        to="/bots/$botID/mcp"
                        params={{ botID: bot.id }}
                        className="font-medium text-primary hover:underline"
                      >
                        {zh ? "查看" : "Review"}
                      </Link>
                    </div>
                  )}
                </div>
              );
            })}
          </div>
        )}
      </div>
    </section>
  );
}

function BotLibrarySection({ bot }: { bot: Bot }) {
  useLocale();
  const dirPath = botLibraryDir(bot);
  const listQuery = useQuery({
    queryKey: botKeys.subtree(dirPath),
    staleTime: 60_000,
    retry: false,
    refetchOnWindowFocus: false,
    refetchOnMount: false,
    queryFn: async () => {
      try {
        return await unwrap<LibraryNode[]>(
          client.GET("/api/v1/library/files/list", {
            params: { query: { path: dirPath, limit: 50 } },
          }),
        );
      } catch (err) {
        if (missingResource(err)) return [];
        throw err;
      }
    },
  });

  const nodes = listQuery.data ?? [];

  return (
    <section
      aria-label={workbenchText.botsLibraryAria}
      data-bot-library-subtree=""
      className="flex min-w-0 flex-col gap-2"
    >
      <div className="flex items-center justify-between gap-2">
        <h2 className="text-xs font-semibold text-foreground">{workbenchText.botsLibraryTitle}</h2>
        <Link
          to="/library"
          search={{ path: dirPath } as never}
          className="inline-flex items-center gap-0.5 text-xs text-muted-foreground transition-colors hover:text-foreground"
        >
          <span>{workbenchText.botsLibraryOpenLink}</span>
          <ChevronRight className="size-3.5" aria-hidden />
        </Link>
      </div>

      <div className="overflow-hidden rounded-lg border border-border-subtle bg-background">
        <div
          title={dirPath}
          className="flex items-center gap-2 border-b border-border-subtle bg-sidebar/60 px-3 py-2 font-mono text-xs text-sidebar-foreground"
        >
          <Folder className="size-3.5 shrink-0" aria-hidden />
          <span className="min-w-0 truncate">{`${dirPath.replace(/^\/+/, "")}/`}</span>
        </div>

        {listQuery.isPending ? (
          <div className="p-3">
            <Skeleton className="h-12" />
          </div>
        ) : nodes.length === 0 ? (
          <div className="px-3 py-4 text-[12.5px] text-muted-foreground">
            {workbenchText.botsLibraryEmptyShort}
          </div>
        ) : (
          <div className="divide-y divide-border-subtle">
            {nodes.map((node) => {
              const path = node.path || `${dirPath}/${node.id}`;
              const label = basename(path);
              const isDir = node.kind === "directory";
              return (
                <Link
                  key={node.id || path}
                  to="/library"
                  search={(node.id ? { nodeID: node.id } : { path }) as never}
                  className="flex items-center gap-2 px-3 py-2 text-[12.5px] text-foreground transition-colors hover:bg-hover/65"
                >
                  {isDir ? (
                    <Folder className="size-3.5 shrink-0 text-muted-foreground" aria-hidden />
                  ) : (
                    <FileText className="size-3.5 shrink-0 text-muted-foreground" aria-hidden />
                  )}
                  <span className="min-w-0 flex-1 truncate">{label}</span>
                </Link>
              );
            })}
          </div>
        )}
      </div>
    </section>
  );
}

export function BotDetailArticle({
  bot,
  automations,
  deleteConflict,
  savingModel,
  onModelChange,
  onSoulDirtyChange,
  onSoulEditingChange,
}: {
  bot: Bot;
  automations: Automation[];
  deleteConflict: BotReferenceConflict | null;
  savingModel?: boolean;
  onModelChange?: (nextModel: string) => void;
  onSoulDirtyChange?: (dirty: boolean) => void;
  onSoulEditingChange?: (editing: boolean) => void;
}) {
  useLocale();
  const isPluginBot = Boolean(bot.ownerPlugin);

  const ownedRules = useMemo(
    () => automations.filter((rule) => rule.botID === bot.id),
    [automations, bot.id],
  );

  const automationNameByID = useMemo(
    () => new Map(automations.map((r) => [r.id, r.name])),
    [automations],
  );

  const runsQuery = useQuery({
    queryKey: runKeys.list({ botID: bot.id, limit: 10 }),
    staleTime: 15_000,
    queryFn: () =>
      unwrap<RunsResp>(
        client.GET("/api/v1/runs", {
          params: { query: { botID: bot.id, limit: 10 } },
        }),
      ),
  });

  const allRecentRuns: Run[] = useMemo(() => {
    const data = runsQuery.data;
    if (!data) return [];
    const seen = new Set<string>();
    const out: Run[] = [];
    for (const r of [...(data.queued ?? []), ...(data.runs ?? data.items ?? [])]) {
      if (!seen.has(r.id)) {
        seen.add(r.id);
        out.push(r);
      }
    }
    return out;
  }, [runsQuery.data]);

  const recentRuns = useMemo(() => allRecentRuns.slice(0, 5), [allRecentRuns]);
  const latestStartedRun = allRecentRuns.find((r) => Boolean(r.startedAt?.trim()));
  const latestRunTime = latestStartedRun?.startedAt
    ? formatRelative(latestStartedRun.startedAt)
    : workbenchText.botsMetaLastRunNever;
  const createdDate = formatDateTime(bot.createdAt).split(" ")[0] || "—";
  const ruleCount = ownedRules.length || bot.automationCount || 0;

  const conflictSummaryText = deleteConflict
    ? deleteConflict.automationIDs.length > 0 && deleteConflict.chatSessionIDs.length > 0
      ? formatMessage(workbenchText.botsDeleteConflictSummary, {
          rules: deleteConflict.automationIDs.length,
          chats: deleteConflict.chatSessionIDs.length,
        })
      : deleteConflict.automationIDs.length > 0
        ? formatMessage(workbenchText.botsDeleteConflictRulesOnly, {
            rules: deleteConflict.automationIDs.length,
          })
        : formatMessage(workbenchText.botsDeleteConflictChatsOnly, {
            chats: deleteConflict.chatSessionIDs.length,
          })
    : "";

  return (
    <article
      data-bot-detail-article=""
      className="@container/article mx-auto box-content flex max-w-(--doc-width) flex-col gap-6 px-6 pt-7 pb-12 sm:px-10"
    >
      {deleteConflict && (
        <div
          role="alert"
          data-bot-delete-conflict=""
          className="flex flex-col gap-2.5 rounded-lg border border-destructive/35 bg-destructive-soft px-4 py-3 text-xs text-foreground"
        >
          <div className="flex items-start gap-2 font-medium text-destructive">
            <AlertTriangle className="mt-0.5 size-4 shrink-0" aria-hidden />
            <span>{conflictSummaryText}</span>
          </div>

          {deleteConflict.automationIDs.length > 0 && (
            <ul className="flex flex-col gap-1 pl-6">
              {deleteConflict.automationIDs.map((id) => (
                <li key={id}>
                  <Link
                    to="/automations/$automationID"
                    params={{ automationID: id }}
                    className="inline-flex items-center gap-0.5 font-medium text-foreground hover:text-primary hover:underline"
                  >
                    <span>{automationNameByID.get(id) || workbenchText.botsRulesHeading}</span>
                    <ChevronRight className="size-3.5 text-muted-foreground" aria-hidden />
                  </Link>
                </li>
              ))}
            </ul>
          )}

          {deleteConflict.chatSessionIDs.length > 0 && (
            <div className="flex flex-wrap items-center gap-2 pl-6 text-muted-foreground">
              <span>
                {formatMessage(workbenchText.botsDeleteConflictChatsCount, {
                  count: deleteConflict.chatSessionIDs.length,
                })}
              </span>
              <Link
                to="/assistant"
                className="inline-flex items-center gap-0.5 font-medium text-primary hover:underline"
              >
                <span>{workbenchText.botsDeleteConflictChatsLink}</span>
                <ChevronRight className="size-3.5" aria-hidden />
              </Link>
            </div>
          )}
        </div>
      )}

      <div className="flex items-start gap-4">
        <BotAvatar id={bot.id} avatar={bot.avatar} name={bot.name} disabled={!bot.enabled} size="lg" />
        <div className="flex min-w-0 flex-1 flex-col gap-1">
          <div className="flex flex-wrap items-center gap-2">
            <p
              title={bot.name}
              className="m-0 line-clamp-2 text-[20px] font-semibold leading-[1.35] text-foreground"
            >
              {bot.name}
            </p>
            {bot.ownerPlugin && (
              <Link
                to="/settings/plugins/installed/$name"
                params={{ name: bot.ownerPlugin }}
                search={{ tab: "automation" }}
                className="inline-flex items-center gap-1 rounded-chip border border-border bg-muted/40 px-2 py-0.5 font-mono text-xs text-foreground transition-colors hover:bg-hover"
              >
                <Puzzle className="size-3 shrink-0 text-muted-foreground" aria-hidden />
                <span>{bot.ownerPlugin}</span>
              </Link>
            )}
            {bot.suspended && (
              <Badge tone="warning" className="gap-1 px-1.5 py-0 text-xs whitespace-nowrap">
                <PauseCircle className="size-3 shrink-0" aria-hidden />
                {workbenchText.botsStatusSuspended}
              </Badge>
            )}
          </div>
          {bot.description?.trim() && (
            <p className="line-clamp-3 text-[13px] leading-[1.6] text-sidebar-foreground wrap-anywhere">
              {formatPromptPlainText(bot.description.trim())}
            </p>
          )}
          <span className="mt-0.5 text-xs text-muted-foreground">
            {formatMessage(workbenchText.botsMetaSummary, {
              rules: ruleCount,
              lastRun: latestRunTime,
              createdAt: createdDate,
            })}
          </span>
        </div>
      </div>

      {onModelChange && (
        <div className="flex flex-wrap items-center justify-between gap-3 rounded-lg border border-border-subtle bg-background px-4 py-2.5">
          <span className="text-[13px] font-medium text-foreground">{workbenchText.botsColModel}</span>
          <div className="w-full max-w-[280px]">
            <ModelSelect
              aria-label={formatMessage(workbenchText.botsModelLabel, { name: bot.name })}
              emptyLabel={workbenchText.botsModelDefault}
              value={bot.model ?? ""}
              disabled={savingModel}
              onChange={onModelChange}
            />
          </div>
        </div>
      )}

      <BotSoulCard
        key={`${bot.id}:${botSoulPath(bot)}`}
        bot={bot}
        onDirtyChange={onSoulDirtyChange}
        onEditingChange={onSoulEditingChange}
      />

      {!isPluginBot && <BotMCPSection bot={bot} />}

      <div className={isPluginBot ? "grid grid-cols-1 gap-4" : "grid grid-cols-1 gap-4 @min-[640px]/article:grid-cols-2"}>
        <section
          aria-label={workbenchText.botsRulesHeading}
          data-bot-linked-rules=""
          className="flex min-w-0 flex-col gap-2"
        >
          <div className="flex items-center justify-between gap-2">
            <h2 className="text-xs font-semibold text-foreground">
              {workbenchText.botsRulesHeading}{" "}
              <span className="font-normal text-muted-foreground tabular">{ownedRules.length}</span>
            </h2>
            <Link
              to="/automations/new"
              search={{ botID: bot.id }}
              className="inline-flex items-center gap-1 text-xs text-muted-foreground transition-colors hover:text-foreground"
            >
              <Plus className="size-3.5" aria-hidden />
              <span>{workbenchText.botsNewRuleLink}</span>
            </Link>
          </div>

          <div className="overflow-hidden rounded-lg border border-border-subtle bg-background">
            {ownedRules.length === 0 ? (
              <div className="px-3 py-4 text-[12.5px] text-muted-foreground">
                {workbenchText.botsNoRulesShortDesc}
              </div>
            ) : (
              <div className="divide-y divide-border-subtle">
                {ownedRules.map((rule) => (
                  <Link
                    key={rule.id}
                    to="/automations/$automationID"
                    params={{ automationID: rule.id }}
                    className="flex items-center gap-2.5 px-3 py-2.5 text-left transition-colors hover:bg-hover/65"
                  >
                    <span className="flex min-w-0 flex-1 flex-col gap-0.5">
                      <span className="truncate text-[13px] font-medium text-foreground">
                        {rule.name}
                      </span>
                      <span className="truncate text-xs text-muted-foreground">
                        {formatSchedule(rule)}
                      </span>
                    </span>
                    <span className="shrink-0 text-xs text-muted-foreground">
                      {rule.suspended
                        ? workbenchText.botsRuleStateSuspended
                        : rule.enabled
                          ? workbenchText.botsRuleStateEnabled
                          : workbenchText.botsRuleStateDisabled}
                    </span>
                    <RulePermissionBadge mode={rule.permissionMode} />
                  </Link>
                ))}
              </div>
            )}
          </div>
        </section>

        {!isPluginBot && <BotLibrarySection bot={bot} />}
      </div>

      <section
        aria-label={workbenchText.botsRecentRunsTitle}
        data-bot-recent-runs=""
        className="flex flex-col gap-2"
      >
        <div className="flex items-center justify-between gap-2">
          <h2 className="text-xs font-semibold text-foreground">{workbenchText.botsRecentRunsTitle}</h2>
          <Link
            to="/runs"
            search={{ botID: bot.id }}
            className="inline-flex items-center gap-0.5 text-xs text-muted-foreground transition-colors hover:text-foreground"
          >
            <span>{workbenchText.botsAllRunsLink}</span>
            <ChevronRight className="size-3.5" aria-hidden />
          </Link>
        </div>

        <div className="overflow-hidden rounded-lg border border-border-subtle bg-background">
          {runsQuery.isPending ? (
            <div className="p-3">
              <Skeleton className="h-14" />
            </div>
          ) : runsQuery.error ? (
            <div className="p-3">
              <LoadError resource="runs" error={runsQuery.error} onRetry={() => void runsQuery.refetch()} />
            </div>
          ) : recentRuns.length === 0 ? (
            <div className="px-3 py-4 text-[12.5px] text-muted-foreground">
              {workbenchText.botsNoRecentRuns}
            </div>
          ) : (
            <div className="divide-y divide-border-subtle">
              {recentRuns.map((run) => {
                const detail = run.error?.trim() || run.summary?.trim() || "";
                return (
                  <Link
                    key={run.id}
                    to="/runs/$runID"
                    params={{ runID: run.id }}
                    className="flex items-center gap-2.5 px-3 py-2.5 text-[12.5px] transition-colors hover:bg-hover/65"
                  >
                    <RecentRunIcon status={run.status} />
                    <span className="min-w-0 flex-1 truncate">
                      <span className="font-medium text-foreground">{displayRunTitle(run)}</span>
                      {detail && (
                        <span className="text-muted-foreground"> · {detail}</span>
                      )}
                    </span>
                    <span className="shrink-0 text-[11.5px] text-muted-foreground tabular whitespace-nowrap">
                      {formatRelative(run.startedAt) || "—"}
                    </span>
                  </Link>
                );
              })}
            </div>
          )}
        </div>
      </section>
    </article>
  );
}
