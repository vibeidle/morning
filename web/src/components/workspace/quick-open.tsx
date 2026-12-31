import { useQuery, useQueryClient } from "@tanstack/react-query";
import { BookOpen, FileText, Folder, Inbox, LayoutDashboard, ListChecks, MessageSquare, MessagesSquare, Search, Send, Settings, Table2, UserRound, Users, type LucideIcon } from "lucide-react";
import { Dialog } from "radix-ui";
import { useEffect, useId, useRef, useState } from "react";
import { ChannelIcon } from "@/components/channel-icon";
import { MatchBadge } from "@/components/entities/entity-ui";
import { useEvidencePeek } from "@/components/evidence-peek";
import { useSettingsModal, type SettingsSection } from "@/components/settings/settings-context";
import { Spinner } from "@/components/ui/display";
import { client, unwrap, type Channel, type DirectoryItem, type Schemas } from "@/lib/api";
import { channelKeys, channelLabel } from "@/lib/channels";
import { isPrimaryModifier, modKeyCap, modShortcut } from "@/lib/platform";
import { cn } from "@/lib/utils";
import { libraryName, parentPath, readNode, type WorkspaceNode } from "@/lib/workspace";
import { workspaceKeys } from "@/lib/workspace-listing";
import { formatMessage } from "@/locales/format-message";
import { shellText } from "@/locales/workspace";

type Match = Schemas["http.WorkspaceNodeMatchResp"] & { id?: string };
type MessageSearchResp = Schemas["http.MessageSearchResp"];
type MessageSearchItem = Schemas["http.MessageSearchItemResp"];

type FederatedMessageMatch = {
  item: MessageSearchItem;
  mode: "live" | "backup";
  channelName: string;
  uri: string;
};

export type RecentLibraryItem = {
  id: string;
  path: string;
  kind: "directory" | "document" | "table" | "dashboard";
  name: string;
};

type PaletteEntry =
  | { group: "recent"; key: string; match: RecentLibraryItem }
  | { group: "commands"; key: string; label: string; hint?: string; icon: LucideIcon; keywords: string[]; run: () => void }
  | { group: "channels"; key: string; channel: Channel; label: string }
  | { group: "library"; key: string; match: Match }
  | { group: "people"; key: string; person: DirectoryItem }
  | { group: "messages"; key: string; message: FederatedMessageMatch }
  | { group: "fulltext"; key: string; label: string };

const recentKey = "morning-library-recent";
const recentLimit = 8;

function isRecentItem(value: unknown): value is RecentLibraryItem {
  if (!value || typeof value !== "object") return false;
  const item = value as Record<string, unknown>;
  return typeof item.id === "string" && item.id.startsWith("node_") &&
    typeof item.path === "string" &&
    (item.kind === "directory" || item.kind === "document" || item.kind === "table" || item.kind === "dashboard") &&
    typeof item.name === "string";
}

function readRecentStored(): RecentLibraryItem[] {
  try {
    const raw: unknown = JSON.parse(localStorage.getItem(recentKey) ?? "[]");
    if (Array.isArray(raw)) return raw.filter(isRecentItem).slice(0, recentLimit);
  } catch {
  }
  return [];
}

function saveRecent(items: RecentLibraryItem[]) {
  try {
    localStorage.setItem(recentKey, JSON.stringify(items.slice(0, recentLimit)));
  } catch {
  }
}

function formatMessageURI(channelID: string, sessionID: string, messageID: string): string {
  const esc = (value: string) =>
    encodeURIComponent(value).replace(/[!'()*]/g, c => "%" + c.charCodeAt(0).toString(16).toUpperCase());
  return `morning://channels/${esc(channelID)}/sessions/${esc(sessionID)}/messages/${esc(messageID)}`;
}

/** useRememberLibraryNode stores structured Library metadata locally so empty-query QuickOpen needs zero requests. */
export function useRememberLibraryNode(node?: Pick<WorkspaceNode, "id" | "path" | "kind" | "definition">) {
  const id = node?.id;
  const path = node?.path;
  const kind = node?.kind;
  const name = node ? (node.definition?.name || libraryName(node)) : "";
  useEffect(() => {
    if (!id || !path || path === "/" || !kind || (kind !== "directory" && kind !== "document" && kind !== "table" && kind !== "dashboard")) return;
    const entry: RecentLibraryItem = { id, path, kind, name };
    saveRecent([entry, ...readRecentStored().filter(previous => previous.id !== id)]);
  }, [id, path, kind, name]);
}

function Highlight({ name, text }: { name: string; text: string }) {
  const match = text ? new RegExp(text.replace(/[.*+?^${}()|[\]\\]/g, "\\$&"), "iu").exec(name) : null;
  if (!match) return name;
  return <>{name.slice(0, match.index)}<strong className="font-semibold text-primary">{match[0]}</strong>{name.slice(match.index + match[0].length)}</>;
}

export function QuickOpen({ close, restoreFocus, openNode, openSearch, navigateTo }: {
  close: () => void;
  restoreFocus: () => void;
  openNode: (id: string, beside?: boolean) => void;
  openSearch: (text: string) => void;
  navigateTo?: (href: string) => void;
}) {
  const queryClient = useQueryClient();
  const { openSettings } = useSettingsModal();
  const evidencePeek = useEvidencePeek();
  const [text, setText] = useState("");
  const [debouncedLocal, setDebouncedLocal] = useState("");
  const [debouncedMessages, setDebouncedMessages] = useState("");
  const [selectedKey, setSelectedKey] = useState<string | undefined>(undefined);
  const [openFailed, setOpenFailed] = useState(false);
  const [recentItems] = useState<RecentLibraryItem[]>(() => readRecentStored());
  const opening = useRef<AbortController | null>(null);
  const input = useRef<HTMLInputElement>(null);
  const list = useId();
  const queryText = text.trim();

  useEffect(() => {
    if (!queryText) return;
    const timer = window.setTimeout(() => setDebouncedLocal(queryText), 120);
    return () => window.clearTimeout(timer);
  }, [queryText]);

  useEffect(() => {
    if (!queryText) return;
    const timer = window.setTimeout(() => setDebouncedMessages(queryText), 280);
    return () => window.clearTimeout(timer);
  }, [queryText]);

  useEffect(() => () => opening.current?.abort(), []);

  const waitingLocal = !!queryText && queryText !== debouncedLocal;
  const waitingMessages = !!queryText && queryText !== debouncedMessages;

  const libraryQuery = useQuery({
    queryKey: workspaceKeys.quickOpen(debouncedLocal),
    queryFn: ({ signal }) => unwrap<Match[]>(client.GET("/api/v1/workspace/nodes", {
      params: { query: { nameContains: debouncedLocal, limit: 20 } }, signal,
    })),
    enabled: !!debouncedLocal && !waitingLocal,
    retry: false,
    gcTime: 0,
    networkMode: "always",
    refetchOnWindowFocus: false,
  });

  const directoryQuery = useQuery({
    queryKey: ["quick-open-directory", debouncedLocal],
    queryFn: ({ signal }) => unwrap<Schemas["http.DirectoryResp"]>(client.GET("/api/v1/directory", {
      params: { query: { keyword: debouncedLocal, limit: 8 } }, signal,
    })),
    enabled: !!debouncedLocal && !waitingLocal,
    retry: false,
    gcTime: 0,
    networkMode: "always",
    refetchOnWindowFocus: false,
  });

  const messagesQuery = useQuery({
    queryKey: ["quick-open-messages", debouncedMessages],
    queryFn: ({ signal }) => unwrap<MessageSearchResp>(client.POST("/api/v1/messages/search", {
      body: { keyword: debouncedMessages, limit: 5 }, signal,
    })),
    enabled: !!debouncedMessages && !waitingMessages,
    retry: false,
    gcTime: 0,
    networkMode: "always",
    refetchOnWindowFocus: false,
  });

  const cachedChannels = (
    queryClient.getQueryData<Channel[]>(channelKeys.sidebar())
    ?? queryClient.getQueryData<Channel[]>(channelKeys.all())
    ?? []
  ).filter(channel => !channel.disabled);
  const channelNames = new Map(cachedChannels.map(channel => [channel.id, channelLabel(channel)]));
  const lower = queryText.toLowerCase();

  const openHref = (href: string) => {
    close();
    navigateTo?.(href);
  };
  const openSettingsSection = (section?: SettingsSection) => {
    close();
    openSettings(section);
  };

  const navCommands: Extract<PaletteEntry, { group: "commands" }>[] = [
    { group: "commands", key: "nav-chat", label: shellText("ShellChat"), icon: MessageSquare, keywords: ["chat", "assistant", "聊天", "助手"], run: () => openHref("/assistant") },
    { group: "commands", key: "nav-automations", label: shellText("ShellAutomations"), icon: ListChecks, keywords: ["automations", "runs", "outbox", "自动化", "运行", "发送"], run: () => openHref("/automations") },
    { group: "commands", key: "nav-library", label: shellText("ShellLibrary"), icon: BookOpen, keywords: ["library", "workspace", "资料", "资料库"], run: () => openHref("/workspace") },
    { group: "commands", key: "nav-people", label: shellText("ShellPeople"), icon: Users, keywords: ["people", "entities", "groups", "人与群", "人和群"], run: () => openHref("/entities") },
    { group: "commands", key: "cmd-settings", label: shellText("ShellSettings"), hint: modShortcut(","), icon: Settings, keywords: ["settings", "general", "preferences", "appearance", "theme", "language", "设置", "通用", "外观", "语言"], run: () => openSettingsSection("general") },
    { group: "commands", key: "nav-attention", label: "待确认", icon: Inbox, keywords: ["attention", "needs you", "approvals", "待确认", "审批", "草稿", "需关注"], run: () => openHref("/attention") },
    { group: "commands", key: "nav-outbox", label: "发件箱", icon: Send, keywords: ["outbox", "sent", "broadcast", "发件箱", "群发", "发送记录"], run: () => openHref("/outbox") },
    { group: "commands", key: "cmd-settings-network", label: `${shellText("ShellSettings")} · ${shellText("ShellNetwork")}`, icon: Settings, keywords: ["network", "gateway", "lan", "api", "keys", "webhooks", "remotes", "网络", "网关", "局域网", "密钥", "远程", "推送"], run: () => openSettingsSection("network") },
    { group: "commands", key: "cmd-settings-storage", label: `${shellText("ShellSettings")} · ${shellText("ShellStorage")}`, icon: Settings, keywords: ["storage", "files", "s3", "oss", "存储", "文件存储"], run: () => openSettingsSection("storage") },
    { group: "commands", key: "cmd-settings-channels", label: `${shellText("ShellSettings")} · ${shellText("ShellChannels")}`, icon: Settings, keywords: ["channels", "connect", "通道", "接入"], run: () => openSettingsSection("channels") },
    { group: "commands", key: "cmd-settings-models", label: `${shellText("ShellSettings")} · ${shellText("ShellModels")}`, icon: Settings, keywords: ["models", "providers", "模型", "供应商", "服务商"], run: () => openSettingsSection("models") },
    { group: "commands", key: "cmd-settings-tools", label: `${shellText("ShellSettings")} · ${shellText("ShellToolsSkills")}`, icon: Settings, keywords: ["tools", "skills", "mcp", "工具", "技能"], run: () => openSettingsSection("tools-skills") },
    { group: "commands", key: "cmd-settings-mcp", label: `${shellText("ShellSettings")} · ${shellText("ShellMCPServers")}`, icon: Settings, keywords: ["mcp", "servers", "magpie", "external", "服务器", "外部工具"], run: () => { close(); openSettings("tools-skills", { toolsSkillsLeaf: "mcp" }); } },
    { group: "commands", key: "cmd-settings-plugins", label: `${shellText("ShellSettings")} · ${shellText("Plugins")}`, icon: Settings, keywords: ["plugins", "extensions", "插件", "扩展"], run: () => openSettingsSection("plugins") },
    { group: "commands", key: "cmd-settings-about", label: `${shellText("ShellSettings")} · ${shellText("ShellAbout")}`, icon: Settings, keywords: ["about", "version", "docs", "logs", "github", "关于", "版本", "文档", "日志"], run: () => openSettingsSection("about") },
  ];

  const loadingLibrary = !!queryText && (waitingLocal || libraryQuery.isFetching || libraryQuery.isPending);
  const loadingMessages = !!queryText && (waitingMessages || messagesQuery.isFetching || messagesQuery.isPending);
  const libraryMatches = queryText && !loadingLibrary ? (libraryQuery.data ?? []) : [];
  const peopleMatches = queryText && !waitingLocal ? (directoryQuery.data?.items ?? []) : [];
  const messageMatches: FederatedMessageMatch[] = queryText && !waitingMessages
    ? (messagesQuery.data?.groups ?? []).flatMap(group =>
        (group.items ?? []).map(item => ({
          item,
          mode: group.mode,
          channelName: channelNames.get(group.channelID) ?? group.channelID,
          uri: item.uri || formatMessageURI(item.channelID || group.channelID, item.sessionID ?? "", item.id),
        })),
      ).slice(0, 12)
    : [];

  const matchedChannels = cachedChannels
    .map(channel => ({ channel, label: channelLabel(channel) }))
    .filter(({ channel, label }) => !queryText || label.toLowerCase().includes(lower) || (channel.type ?? "").toLowerCase().includes(lower))
    .slice(0, 5);

  const matchedCommands = queryText
    ? navCommands.filter(cmd => cmd.label.toLowerCase().includes(lower) || cmd.keywords.some(k => k.includes(lower))).slice(0, 5)
    : navCommands.slice(0, 5);

  const fullText = formatMessage(shellText("QuickOpenFullTextQuery"), { query: text });

  const entries: PaletteEntry[] = !queryText
    ? [
      ...recentItems.map(match => ({ group: "recent" as const, key: `recent:${match.id}`, match })),
      ...matchedCommands,
      ...matchedChannels.map(({ channel, label }) => ({ group: "channels" as const, key: `ch:${channel.id}`, channel, label })),
    ]
    : [
      ...libraryMatches.map(match => ({ group: "library" as const, key: `lib:${match.path}`, match })),
      ...peopleMatches.map(person => ({ group: "people" as const, key: `person:${person.identityURI}`, person })),
      ...messageMatches.map(message => ({ group: "messages" as const, key: `msg:${message.item.channelID}:${message.item.sessionID ?? ""}:${message.item.id}`, message })),
      ...matchedCommands,
      ...matchedChannels.map(({ channel, label }) => ({ group: "channels" as const, key: `ch:${channel.id}`, channel, label })),
      ...(!loadingLibrary ? [{ group: "fulltext" as const, key: "fulltext", label: fullText }] : []),
    ];

  const count = entries.length;
  const matchedIndex = selectedKey ? entries.findIndex(entry => entry.key === selectedKey) : -1;
  const active = count ? (matchedIndex >= 0 ? matchedIndex : 0) : -1;
  const activeID = active < 0 ? undefined : `${list}-${active}`;

  useEffect(() => {
    if (activeID) document.getElementById(activeID)?.scrollIntoView?.({ block: "nearest" });
  }, [activeID]);

  const select = async (index: number, beside = false) => {
    if (opening.current || index < 0 || index >= entries.length) return;
    const entry = entries[index];
    if (entry.group === "commands") {
      if (beside) return;
      entry.run();
      return;
    }
    if (entry.group === "channels") {
      if (beside) return;
      openHref(`/channels/${encodeURIComponent(entry.channel.id)}`);
      return;
    }
    if (entry.group === "people") {
      if (beside) return;
      openHref(`/entities?${new URLSearchParams({ uri: entry.person.identityURI })}`);
      return;
    }
    if (entry.group === "messages") {
      if (beside) return;
      close();
      if (entry.message.item.sessionID && evidencePeek.available) {
        evidencePeek.openEvidence(entry.message.uri);
      } else if (entry.message.item.sessionID) {
        navigateTo?.(`/chat/${encodeURIComponent(entry.message.item.channelID)}/${encodeURIComponent(entry.message.item.sessionID)}?message=${encodeURIComponent(entry.message.item.id)}`);
      }
      return;
    }
    if (entry.group === "fulltext") {
      if (beside) return;
      close();
      openSearch(text);
      return;
    }
    const match = entry.match;
    if (beside && match.kind !== "table") return;
    if (match.id) {
      close();
      openNode(match.id, beside);
      return;
    }
    const attempt = new AbortController();
    opening.current = attempt;
    setOpenFailed(false);
    try {
      const node = await readNode({ path: match.path }, attempt.signal);
      if (attempt.signal.aborted) return;
      if (node.id) {
        close();
        openNode(node.id, beside);
      } else setOpenFailed(true);
    } catch {
      if (!attempt.signal.aborted) setOpenFailed(true);
    } finally {
      if (opening.current === attempt) opening.current = null;
    }
  };

  const row = (index: number) => ({
    id: `${list}-${index}`,
    role: "option",
    "aria-selected": index === active,
    className: cn("flex min-h-9 cursor-pointer items-center gap-2.5 rounded-control px-2.5 text-base leading-[1.45] active:bg-active", index === active && "bg-hover"),
    onMouseDown: (event: React.MouseEvent) => event.preventDefault(),
    onPointerMove: () => setSelectedKey(entries[index]?.key),
    onClick: () => void select(index),
  });

  const keycap = "rounded-chip bg-background px-[5px] py-px font-sans text-[11px] leading-[normal] font-medium text-muted-foreground shadow-[inset_0_0_0_1px_var(--input),0_1px_0_var(--input)]";

  const renderGroupHeading = (group: PaletteEntry["group"]) => {
    if (group === "recent") return shellText("QuickOpenRecent");
    if (group === "commands") return shellText("QuickOpenNavigation");
    if (group === "channels") return shellText("ShellChannels");
    if (group === "library") return shellText("ShellLibrary");
    if (group === "people") return shellText("QuickOpenPeople");
    if (group === "messages") return shellText("QuickOpenMessages");
    return undefined;
  };

  let previousGroup: PaletteEntry["group"] | undefined;
  const noMatches = !!queryText && !libraryMatches.length && !peopleMatches.length && !messageMatches.length && !loadingLibrary && !libraryQuery.isError && !matchedCommands.length && !matchedChannels.length;

  return <Dialog.Root open onOpenChange={open => { if (!open) close(); }}>
    <Dialog.Portal>
      <Dialog.Overlay className="fixed inset-0 z-50 bg-scrim" />
      <Dialog.Content className="fixed left-1/2 top-[14dvh] z-50 flex max-h-[72dvh] w-[calc(100%-2rem)] max-w-[640px] -translate-x-1/2 flex-col overflow-hidden rounded-dialog bg-popover text-popover-foreground shadow-dialog"
        aria-describedby={undefined} onOpenAutoFocus={event => { event.preventDefault(); input.current?.focus(); }}
        onCloseAutoFocus={event => { event.preventDefault(); restoreFocus(); }}>
        <Dialog.Title className="sr-only">{shellText("ShellQuickOpenTitle")}</Dialog.Title>
        <div className="flex h-[52px] shrink-0 items-center gap-2.5 border-b px-4">
          <Search className="icon-size-standard icon-foreground shrink-0" aria-hidden />
          <input ref={input} role="combobox" aria-label={shellText("QuickOpenInput")} aria-controls={list} aria-expanded="true" aria-autocomplete="list" aria-activedescendant={activeID}
            autoCapitalize="none" autoCorrect="off" spellCheck={false} autoComplete="off"
            placeholder={shellText("QuickOpenInput")} className="h-auto min-w-0 flex-1 rounded-none bg-transparent px-0.5 py-px text-doc leading-[1.45] outline-none" value={text}
            onChange={event => {
              opening.current?.abort();
              opening.current = null;
              const next = event.target.value;
              setText(next);
              setDebouncedLocal("");
              setDebouncedMessages("");
              setSelectedKey(undefined);
              setOpenFailed(false);
            }}
            onKeyDown={event => {
              if (event.nativeEvent.isComposing) return;
              if (event.key === "Enter" && !event.altKey && !event.shiftKey) {
                const openBeside = isPrimaryModifier(event);
                if (openBeside || (!event.metaKey && !event.ctrlKey)) {
                  event.preventDefault();
                  void select(active, openBeside);
                }
              } else if (count && (event.key === "ArrowDown" || event.key === "ArrowUp")) {
                event.preventDefault();
                const nextIndex = (active + (event.key === "ArrowDown" ? 1 : count - 1)) % count;
                setSelectedKey(entries[nextIndex]?.key);
              }
            }}
          />
          <Dialog.Close aria-label={shellText("QuickOpenClose")} className={cn("hover:bg-hover active:bg-active", keycap)}>Esc</Dialog.Close>
        </div>
        <div className="max-h-[420px] min-h-0 overflow-y-auto p-1.5">
          {!queryText && !recentItems.length && <p className="px-2.5 py-1 text-xs text-muted-foreground">{shellText("QuickOpenNoRecent")}</p>}
          {libraryQuery.isError && !loadingLibrary && <p role="alert" className="px-2.5 py-2 text-sm text-destructive">{shellText("QuickOpenReadError")}</p>}
          {noMatches && <p role="status" className="px-2.5 py-2 text-sm text-muted-foreground">{shellText("NoMatches")}</p>}
          <div id={list} role="listbox" aria-label={shellText("QuickOpenResults")} aria-busy={loadingLibrary}>
            {entries.map((entry, index) => {
              const showHeading = entry.group !== previousGroup;
              previousGroup = entry.group;
              const heading = showHeading ? renderGroupHeading(entry.group) : undefined;
              const iconTone = index === active ? "text-foreground" : "icon-muted";
              return <div key={entry.key}>
                {heading && <p className="px-2.5 pt-2 pb-1 text-xs font-medium text-faint first:pt-1">{heading}</p>}
                {entry.group === "recent" || entry.group === "library" ? (() => {
                  const match = entry.match;
                  const Icon = match.kind === "directory" ? Folder : match.kind === "table" ? Table2 : match.kind === "dashboard" ? LayoutDashboard : FileText;
                  const parent = parentPath(match.path).slice(1).split("/").join(" / ");
                  return <div {...row(index)}>
                    <Icon className={cn("icon-size-standard shrink-0", iconTone)} aria-hidden />
                    <span className="min-w-0 truncate" title={match.name}><Highlight name={match.name} text={queryText} /></span>
                    {parent && <span className="ml-auto max-w-[45%] truncate text-sm text-faint" title={parent}>{parent}</span>}
                  </div>;
                })() : entry.group === "people" ? (() => {
                  const Icon = entry.person.kind === "group" ? Users : UserRound;
                  const subtitle = entry.person.notePreview || entry.person.summary || channelNames.get(entry.person.channelID) || "";
                  return <div {...row(index)}>
                    <Icon className={cn("icon-size-standard shrink-0", iconTone)} aria-hidden />
                    <span className="min-w-0 truncate" title={entry.person.name || entry.person.sourceID}>
                      <Highlight name={entry.person.name || entry.person.sourceID} text={queryText} />
                    </span>
                    <MatchBadge item={entry.person} />
                    {subtitle && <span className="ml-auto max-w-[45%] truncate text-xs text-faint" title={subtitle}>{subtitle}</span>}
                  </div>;
                })() : entry.group === "messages" ? (() => {
                  const { item, mode, channelName } = entry.message;
                  const snippet = (item.content ?? "").replace(/\s+/gu, " ").trim() || item.id;
                  const meta = [item.senderName || item.senderID, channelName].filter(Boolean).join(" · ");
                  return <div {...row(index)}>
                    <MessagesSquare className={cn("icon-size-standard shrink-0", iconTone)} aria-hidden />
                    <div className="min-w-0 flex-1 py-1">
                      <span className="block truncate text-sm" title={snippet}>
                        <Highlight name={snippet} text={queryText} />
                      </span>
                      {meta && <span className="block truncate text-xs text-faint">{meta}</span>}
                    </div>
                    {mode === "backup" && <span className="shrink-0 rounded-chip bg-muted px-1.5 py-0.5 text-[11px] text-muted-foreground">{shellText("QuickOpenBackupTag")}</span>}
                  </div>;
                })() : entry.group === "commands" ? (
                  <div {...row(index)}>
                    <entry.icon className={cn("icon-size-standard shrink-0", iconTone)} aria-hidden />
                    <span className="min-w-0 truncate"><Highlight name={entry.label} text={queryText} /></span>
                    {entry.hint && <kbd className="ml-auto font-sans text-xs text-faint">{entry.hint}</kbd>}
                  </div>
                ) : entry.group === "channels" ? (
                  <div {...row(index)}>
                    <ChannelIcon type={entry.channel.type} icon={entry.channel.icon} size={16} tone="mono" className={iconTone} />
                    <span className="min-w-0 truncate"><Highlight name={entry.label} text={queryText} /></span>
                    {!entry.channel.online && <span className="ml-auto shrink-0 text-xs text-faint">{shellText("ShellOfflineShort")}</span>}
                  </div>
                ) : (
                  <div {...row(index)}>
                    <Search className={cn("icon-size-standard shrink-0", iconTone)} aria-hidden />
                    <span className="min-w-0 truncate" title={entry.label}>{entry.label}</span>
                  </div>
                )}
              </div>;
            })}
          </div>
          {loadingMessages && !messageMatches.length && (
            <div data-quick-open-messages-spinner="" className="flex items-center gap-2 px-2.5 py-2 text-xs text-muted-foreground">
              <Spinner className="size-3.5" />
              <span>{shellText("QuickOpenSearchingMessages")}</span>
            </div>
          )}
          {openFailed && <p role="alert" className="px-2.5 py-2 text-sm text-destructive">{shellText("QuickOpenOpenError")}</p>}
        </div>
        <div className="flex shrink-0 flex-wrap gap-x-4 gap-y-1 border-t px-4 py-2 text-xs leading-[1.45] text-faint">
          <span><kbd className={keycap}>↑</kbd> <kbd className={keycap}>↓</kbd> {shellText("QuickOpenMove")}</span><span><kbd className={keycap}>↵</kbd> {shellText("QuickOpenEnter")}</span><span><kbd className={keycap}>{modKeyCap()}</kbd> <kbd className={keycap}>↵</kbd> {shellText("QuickOpenBeside")}</span>
        </div>
      </Dialog.Content>
    </Dialog.Portal>
  </Dialog.Root>;
}
