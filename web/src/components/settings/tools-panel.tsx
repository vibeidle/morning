import { useMutation, useQueries, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link, useRouter } from "@tanstack/react-router";
import { ChevronRight, Pencil, Plus, Puzzle, Server, Trash2, Wrench } from "lucide-react";
import { useMemo, useState, type FormEvent, type ReactNode } from "react";
import { toast } from "sonner";
import { SearchInput, Table, TableSkeleton, Td, TechInfo } from "@/components/common";
import { ConfirmRowAction, MenuRow, RowMenu } from "@/components/object-list";
import type { PluginIconSpec } from "@/components/plugins/plugin-icon";
import { PluginIconTile } from "@/components/plugins/plugin-ui-meta";
import { Button } from "@/components/ui/button";
import { Dialog, DialogContent, DialogFooter, DialogHeader } from "@/components/ui/dialog";
import { Badge, Code, EmptyState, LoadError, Spinner } from "@/components/ui/display";
import { Field, Input, NativeSelect, Textarea } from "@/components/ui/form";
import { DropdownMenuItem, DropdownMenuSeparator } from "@/components/ui/menu";
import { client, errorMessage, jsonObject, parseJSONObject, unwrap, type JSONObject, type MCPServer, type MCPServerDetail, type MCPTool, type Schemas, type Tool } from "@/lib/api";
import { channelLabel, useChannels } from "@/lib/channels";
import { effectiveMCPToolMode, isMCPMode, mcpServerDetailQuery, mcpServersQuery, type MCPMode } from "@/lib/mcp";
import { pluginListQuery } from "@/lib/plugins";
import { channelExtensionToolsQuery, toolKeys, toolsListQuery, toolTemplatesQuery, type ChannelToolSummary } from "@/lib/tools-query";
import { cn, prettyJSON } from "@/lib/utils";
import { formatMessage } from "@/locales/format-message";
import { LocalizedError } from "@/locales/localized-error";
import { useLocale } from "@/locales/runtime";
import { shared } from "@/locales/shared";
import { toolsChinese, toolsEnglish } from "@/locales/tools";

const useText = () => useLocale() === "zh-Hans" ? toolsChinese : toolsEnglish;

const DIRECT_META_TOOL_IDS = new Set(["search", "call", "execute", "ask_user"]);

const domainKeys: Record<string, keyof typeof toolsEnglish> = {
  doc: "domainDoc",
  table: "domainTable",
  inbox: "domainInbox",
  channel: "domainChannel",
  local_agent: "domainLocalAgent",
  message: "domainMessage",
  identity: "domainIdentity",
  directory: "domainDirectory",
  outbox: "domainOutbox",
  file: "domainFile",
  plugin: "domainPlugin",
  automation: "domainAutomation",
  run: "domainRun",
  analyze: "domainAnalyze",
  model: "domainModel",
  skill: "domainSkill",
  mcp: "domainMcp",
  httptool: "domainHttptool",
  storage: "domainStorage",
  apikey: "domainApikey",
  remote: "domainRemote",
  webhook: "domainWebhook",
  system: "domainSystem",
  chat: "domainChat",
};
const DOMAIN_ORDER = Object.keys(domainKeys);

const ID_PATTERN = /^[a-z][a-z0-9_]{0,63}$/;
const validationMessages = {
  "invalid-json": "invalidJSON",
  "not-object": "objectJSON",
  "invalid-id": "idRule",
  "template-required": "toolTypeRequired",
} as const;
type ToolFormError = { code: keyof typeof validationMessages } | { code: "server"; params: { message: string } };
type ToolSourceFilter = "all" | "builtin" | "channel" | "plugin" | "mcp" | "custom";

type PluginToolEntry = {
  key: string;
  id: string;
  pluginName: string;
  pluginIcon?: PluginIconSpec;
  description: string;
  readOnly: boolean;
  inputSchema: unknown;
};

type BuiltinRow = { kind: "builtin"; key: string; tool: Tool };
type CustomRow = { kind: "custom"; key: string; tool: Tool };
type ChannelRow = { kind: "channel"; key: string; tool: ChannelToolSummary; channelName: string };
type PluginRow = { kind: "plugin"; key: string; fn: PluginToolEntry };
type MCPRow = {
  kind: "mcp";
  key: string;
  server: MCPServer;
  tool: MCPTool;
  canonicalName: string;
  effectiveMode: MCPMode;
  isOverridden: boolean;
};
type UnifiedRow = BuiltinRow | CustomRow | ChannelRow | PluginRow | MCPRow;

function mcpScopeBadgeProps(mode: MCPMode, text: typeof toolsEnglish): { label: string; tone: "success" | "neutral" | "outline" } {
  if (mode === "enabled") return { label: text.mcpScopeOn, tone: "success" };
  if (mode === "disabled") return { label: text.mcpScopeOff, tone: "outline" };
  return { label: text.mcpScopeOnDemand, tone: "neutral" };
}

function useTemplates() {
  return useQuery(toolTemplatesQuery());
}

function isHiddenDirectTool(tool: Tool): boolean {
  return Boolean(tool.builtin && (tool.chatDirect || DIRECT_META_TOOL_IDS.has(tool.id)));
}

/** ToolDialog creates a custom HTTP tool or edits an existing one. */
function ToolDialog({ tool, onOpenChange, onCreated }: { tool?: Tool; onOpenChange: (v: boolean) => void; onCreated?: () => void }) {
  const text = useText();
  const queryClient = useQueryClient();
  const templates = useTemplates();
  const [id, setID] = useState(tool?.id ?? "");
  const [template, setTemplate] = useState(tool?.template ?? "");
  const [name, setName] = useState(tool?.name ?? "");
  const [description, setDescription] = useState(tool?.description ?? "");
  const [config, setConfig] = useState(() => prettyJSON(tool?.config ?? {}));
  const [error, setError] = useState<ToolFormError>();

  const selected = templates.data?.find((t) => t.id === template);

  const save = useMutation({
    mutationFn: (parsed: JSONObject) => {
      if (tool) {
        return unwrap(client.PUT("/api/v1/tools/{id}", { params: { path: { id: tool.id } }, body: { name, description, config: parsed } }));
      }
      return unwrap(client.POST("/api/v1/tools", { body: { id, template, name: name || undefined, description, config: parsed } }));
    },
    onSuccess: () => {
      toast.success(tool ? text.updated : text.created);
      if (!tool) onCreated?.();
      void queryClient.invalidateQueries({ queryKey: toolKeys.all() });
      onOpenChange(false);
    },
    onError: (e) => setError({ code: "server", params: { message: errorMessage(e) } }),
  });

  const submit = (event: FormEvent) => {
    event.preventDefault();
    setError(undefined);
    let parsed: JSONObject;
    try {
      parsed = jsonObject(parseJSONObject(config, text.configName));
    } catch (error) {
      if (error instanceof LocalizedError && (error.code === "invalid-json" || error.code === "not-object")) {
        return setError({ code: error.code });
      }
      return setError({ code: "server", params: { message: errorMessage(error) } });
    }
    if (!tool && !ID_PATTERN.test(id)) return setError({ code: "invalid-id" });
    if (!tool && !template) return setError({ code: "template-required" });
    save.mutate(parsed);
  };

  return (
    <Dialog open onOpenChange={onOpenChange}>
      <DialogContent wide>
        <DialogHeader title={tool ? formatMessage(text.editTitle, { id: tool.id }) : text.createTitle} description={text.formHint} />
        <form className="grid gap-4" onSubmit={submit}>
          {error && (
            <div role="alert" className="rounded-md border border-destructive/30 bg-destructive/10 px-3 py-2 text-sm text-destructive">
              {error.code === "server" ? error.params.message : text[validationMessages[error.code]]}
            </div>
          )}
          <div className="grid items-start gap-4 sm:grid-cols-2">
            <Field label={text.id} required={!tool} hint={tool ? text.idFixed : text.idHint}>
              {(p) => <Input {...p} value={id} onChange={(e) => setID(e.target.value)} disabled={!!tool} className="font-mono" />}
            </Field>
            <Field label={text.toolType} required={!tool} hint={tool ? text.toolTypeFixed : undefined}>
              {(p) => (
                <NativeSelect {...p} value={template} onChange={(e) => setTemplate(e.target.value)} disabled={!!tool || templates.isPending}>
                  <option value="">{text.chooseToolType}</option>
                  {templates.data?.map((t) => (
                    <option key={t.id} value={t.id}>
                      {formatMessage(text.toolTypeOption, { name: t.name, id: t.id })}
                    </option>
                  ))}
                  {tool && !templates.data?.some((t) => t.id === tool.template) && <option value={tool.template}>{tool.template}</option>}
                </NativeSelect>
              )}
            </Field>
            <Field label={text.name} hint={text.nameHint}>
              {(p) => <Input {...p} value={name} onChange={(e) => setName(e.target.value)} />}
            </Field>
            <Field label={text.description}>
              {(p) => <Input {...p} value={description} onChange={(e) => setDescription(e.target.value)} />}
            </Field>
          </div>
          {selected?.description && <p className="text-sm text-muted-foreground">{selected.description}</p>}
          <Field label={text.configuration} hint={text.configurationHint}>
            {(p) => <Textarea {...p} value={config} onChange={(e) => setConfig(e.target.value)} className="min-h-56 font-mono text-xs" spellCheck={false} />}
          </Field>
          {selected?.configSchema && (
            <TechInfo title={text.format} items={[[text.config, prettyJSON(selected.configSchema)]]} />
          )}
          <DialogFooter>
            <Button variant="outline" onClick={() => onOpenChange(false)}>
              {text.cancel}
            </Button>
            <Button type="submit" disabled={save.isPending}>
              {save.isPending && <Spinner className="size-4" />} {text.save}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  );
}

function ToolDetail({
  item,
  onClose,
  onOpenPluginTools,
}: {
  item?: UnifiedRow;
  onClose: () => void;
  onOpenPluginTools: (pluginName: string, toolName?: string) => void;
}) {
  const text = useText();
  if (!item) {
    return <Dialog open={false} onOpenChange={() => onClose()}><DialogContent wide /></Dialog>;
  }

  if (item.kind === "channel") {
    const tool = item.tool;
    const toolName = tool.name ?? "";
    return (
      <Dialog open onOpenChange={(v) => !v && onClose()}>
        <DialogContent wide>
          <DialogHeader title={tool.title || toolName} description={tool.description || undefined} />
          <div className="flex flex-wrap gap-1.5">
            <Badge tone="outline">{item.channelName}</Badge>
            {!tool.online && <Badge tone="neutral">{text.offlineSnapshot}</Badge>}
            {tool.readOnly ? <Badge tone="outline">{text.readOnly}</Badge> : <Badge tone="neutral">{text.writable}</Badge>}
            {tool.stream && <Badge tone="outline">{text.streamable}</Badge>}
          </div>
          <TechInfo items={[[text.idLabel, toolName], [text.channelLabel, tool.channelID]]} />
        </DialogContent>
      </Dialog>
    );
  }

  if (item.kind === "plugin") {
    const fn = item.fn;
    return (
      <Dialog open onOpenChange={(v) => !v && onClose()}>
        <DialogContent wide>
          <DialogHeader title={fn.id} description={fn.description || undefined} />
          <div className="flex flex-wrap gap-1.5">
            <button
              type="button"
              onClick={() => {
                onClose();
                onOpenPluginTools(fn.pluginName);
              }}
              className="inline-flex items-center gap-1 rounded-chip border border-border bg-muted/40 px-2 py-0.5 font-mono text-xs text-foreground transition-colors hover:bg-hover"
              data-interface-language-exempt
            >
              <Puzzle className="size-3 text-muted-foreground" aria-hidden />
              <span>{fn.pluginName}</span>
            </button>
            {fn.readOnly ? <Badge tone="outline">{text.readOnly}</Badge> : <Badge tone="neutral">{text.writable}</Badge>}
          </div>
          <div className="grid gap-1.5">
            <h3 className="text-sm font-medium">{text.inputFormat}</h3>
            <Code>{prettyJSON(fn.inputSchema ?? {})}</Code>
          </div>
          <TechInfo items={[[text.idLabel, fn.id], [text.pluginLabel, fn.pluginName]]} />
          <DialogFooter>
            <Button
              variant="ghost"
              className="sm:mr-auto"
              onClick={() => {
                onClose();
                onOpenPluginTools(fn.pluginName);
              }}
            >
              {text.viewPlugin}
            </Button>
            <Button variant="outline" onClick={onClose}>
              {text.cancel}
            </Button>
            <Button
              onClick={() => {
                onClose();
                onOpenPluginTools(fn.pluginName, fn.id);
              }}
            >
              {text.testTool}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    );
  }

  if (item.kind === "mcp") {
    const scope = mcpScopeBadgeProps(item.effectiveMode, text);
    return (
      <Dialog open onOpenChange={(v) => !v && onClose()}>
        <DialogContent wide>
          <DialogHeader title={item.canonicalName} description={item.tool.description || undefined} />
          <div className="flex flex-wrap gap-1.5">
            <Badge tone={scope.tone}>{scope.label}</Badge>
            {item.isOverridden && <Badge tone="outline">{text.mcpScopeOverride}</Badge>}
            {item.tool.readOnlyHint && <Badge tone="outline">{text.readOnly}</Badge>}
          </div>
          <div className="grid gap-1.5">
            <h3 className="text-sm font-medium">{text.inputFormat}</h3>
            <Code>{prettyJSON(item.tool.inputSchema ?? {})}</Code>
          </div>
          <TechInfo items={[[text.idLabel, item.canonicalName]]} />
          <DialogFooter>
            <Button variant="outline" onClick={onClose}>
              {text.cancel}
            </Button>
            <Button asChild onClick={onClose}>
              <Link to="/ai/mcp/$serverID" params={{ serverID: item.server.id }}>
                {text.manageServer}
              </Link>
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    );
  }

  const tool = item.tool;
  return (
    <Dialog open onOpenChange={(v) => !v && onClose()}>
      <DialogContent wide>
        <DialogHeader title={tool.builtin ? (shared.toolTitles[tool.id] ?? tool.name) : tool.name} description={tool.description || undefined} />
        <div className="flex flex-wrap gap-1.5">
          {tool.builtin ? <Badge tone="primary">{text.builtin}</Badge> : <Badge tone="outline">{text.customHttp}</Badge>}
          {tool.managementOnly && <Badge tone="warning" title={text.managementHint}>{text.managementOnly}</Badge>}
          {tool.readOnly ? <Badge tone="outline">{text.readOnly}</Badge> : <Badge tone="neutral">{text.writable}</Badge>}
          {!!tool.timeoutSeconds && <Badge tone="outline">{formatMessage(text.timeoutLabel, { seconds: tool.timeoutSeconds })}</Badge>}
        </div>
        <div className="grid gap-1.5">
          <h3 className="text-sm font-medium">{text.inputFormat}</h3>
          <Code>{prettyJSON(tool.kind === "custom" ? tool.format ?? { type: "text" } : tool.inputSchema ?? {})}</Code>
        </div>
        {!tool.builtin && (
          <div className="grid gap-1.5">
            <h3 className="text-sm font-medium">{text.config}</h3>
            <Code>{prettyJSON(tool.config ?? {})}</Code>
          </div>
        )}
        <TechInfo items={[[text.idLabel, tool.id]]} />
      </DialogContent>
    </Dialog>
  );
}

function ToolRowsTable({
  rows,
  text,
  showContext,
  domainLabel,
  onInspect,
  onEdit,
  onDelete,
  onOpenPluginTools,
}: {
  rows: UnifiedRow[];
  text: typeof toolsEnglish;
  showContext: boolean;
  domainLabel: (domain?: string) => string;
  onInspect: (row: UnifiedRow) => void;
  onEdit: (tool: Tool) => void;
  onDelete: (tool: Tool) => Promise<void>;
  onOpenPluginTools: (pluginName: string, toolName?: string) => void;
}) {
  const hasActions = rows.some((r) => r.kind === "custom");

  const handleRowClick = (event: React.MouseEvent<HTMLTableRowElement>, row: UnifiedRow) => {
    const target = event.target as HTMLElement | null;
    if (target?.closest("button, a, [role='menuitem']")) return;
    onInspect(row);
  };

  return (
    <div className="overflow-x-auto">
      <table className="w-full border-collapse text-sm">
        <tbody>
          {rows.map((row) => {
            if (row.kind === "channel") {
              const t = row.tool;
              const toolName = t.name ?? "";
              const displayTitle = t.title || toolName;
              return (
                <MenuRow key={row.key} menu={false} className="cursor-pointer" onClick={(e) => handleRowClick(e, row)}>
                  <Td className="py-2">
                    <div data-row-title>
                      <button type="button" onClick={() => onInspect(row)} className="inline-flex flex-wrap items-baseline gap-x-2 gap-y-0.5 text-left hover:underline">
                        <span className={cn("font-medium", displayTitle === toolName && "font-mono")}>{displayTitle}</span>
                        {displayTitle !== toolName && <span className="font-mono text-xs text-muted-foreground">{toolName}</span>}
                      </button>
                    </div>
                    {t.description && <p className="mt-0.5 line-clamp-1 max-w-2xl text-xs text-muted-foreground">{t.description}</p>}
                  </Td>
                  <Td className="py-2 text-right whitespace-nowrap">
                    <span className="inline-flex flex-wrap items-center justify-end gap-1.5">
                      {showContext && (
                        <>
                          <span className="text-xs text-muted-foreground" data-interface-language-exempt>{row.channelName}</span>
                          {!t.online && <Badge tone="neutral">{text.offlineSnapshot}</Badge>}
                        </>
                      )}
                      {t.readOnly ? <Badge tone="outline">{text.readOnly}</Badge> : <Badge tone="neutral">{text.writable}</Badge>}
                      {t.stream && <Badge tone="outline">{text.streamable}</Badge>}
                    </span>
                  </Td>
                  {hasActions && <Td className="w-10 py-2 text-right whitespace-nowrap" />}
                </MenuRow>
              );
            }

            if (row.kind === "plugin") {
              const fn = row.fn;
              return (
                <MenuRow key={row.key} menu={false} className="cursor-pointer" onClick={(e) => handleRowClick(e, row)}>
                  <Td className="py-2">
                    <div data-row-title>
                      <button type="button" onClick={() => onInspect(row)} className="inline-flex flex-wrap items-baseline gap-x-2 gap-y-0.5 text-left hover:underline">
                        <span className="font-medium">{fn.id}</span>
                      </button>
                    </div>
                    {fn.description && <p className="mt-0.5 line-clamp-1 max-w-2xl text-xs text-muted-foreground">{fn.description}</p>}
                  </Td>
                  <Td className="py-2 text-right whitespace-nowrap">
                    <span className="inline-flex flex-wrap items-center justify-end gap-1.5">
                      {showContext && (
                        <button
                          type="button"
                          onClick={(e) => {
                            e.stopPropagation();
                            onOpenPluginTools(fn.pluginName);
                          }}
                          title={text.viewPlugin}
                          className="inline-flex items-center gap-1 rounded-chip border border-border bg-muted/40 px-2 py-0.5 font-mono text-xs text-foreground transition-colors hover:bg-hover outline-none focus-visible:ring-2 focus-visible:ring-ring"
                          data-interface-language-exempt
                        >
                          <Puzzle className="size-3 text-muted-foreground" aria-hidden />
                          <span>{fn.pluginName}</span>
                        </button>
                      )}
                      {fn.readOnly ? <Badge tone="outline">{text.readOnly}</Badge> : <Badge tone="neutral">{text.writable}</Badge>}
                    </span>
                  </Td>
                  {hasActions && <Td className="w-10 py-2 text-right whitespace-nowrap" />}
                </MenuRow>
              );
            }

            if (row.kind === "mcp") {
              const scope = mcpScopeBadgeProps(row.effectiveMode, text);
              return (
                <MenuRow key={row.key} menu={false} className="cursor-pointer" onClick={(e) => handleRowClick(e, row)}>
                  <Td className="py-2">
                    <div data-row-title>
                      <button type="button" onClick={() => onInspect(row)} className="inline-flex flex-wrap items-baseline gap-x-2 gap-y-0.5 text-left hover:underline">
                        <span className="font-mono font-medium">{row.canonicalName}</span>
                        {row.tool.title && row.tool.title !== row.tool.name && (
                          <span className="text-xs text-muted-foreground">{row.tool.title}</span>
                        )}
                      </button>
                    </div>
                    {row.tool.description && <p className="mt-0.5 line-clamp-1 max-w-2xl text-xs text-muted-foreground">{row.tool.description}</p>}
                  </Td>
                  <Td className="py-2 text-right whitespace-nowrap">
                    <span className="inline-flex flex-wrap items-center justify-end gap-1.5">
                      {showContext && (
                        <Link
                          to="/ai/mcp/$serverID"
                          params={{ serverID: row.server.id }}
                          onClick={(e) => e.stopPropagation()}
                          className="text-xs text-muted-foreground hover:text-foreground hover:underline"
                        >
                          {row.server.name}
                        </Link>
                      )}
                      <Badge tone={scope.tone}>{scope.label}</Badge>
                      {row.isOverridden && <Badge tone="outline">{text.mcpScopeOverride}</Badge>}
                      {row.tool.readOnlyHint && (
                        <Badge tone="outline">
                          {text.readOnly}
                        </Badge>
                      )}
                    </span>
                  </Td>
                  {hasActions && <Td className="w-10 py-2 text-right whitespace-nowrap" />}
                </MenuRow>
              );
            }

            const t = row.tool;
            const displayTitle = (t.builtin ? (shared.toolTitles[t.id] ?? t.name) : t.name) || t.id;
            return (
              <MenuRow key={row.key} menu={row.kind === "custom"} className="cursor-pointer" onClick={(e) => handleRowClick(e, row)}>
                <Td className="py-2">
                  <div data-row-title>
                    <button type="button" onClick={() => onInspect(row)} className="inline-flex flex-wrap items-baseline gap-x-2 gap-y-0.5 text-left hover:underline">
                      <span className={cn("font-medium", displayTitle === t.id && "font-mono")}>{displayTitle}</span>
                      {displayTitle !== t.id && <span className="font-mono text-xs text-muted-foreground">{t.id}</span>}
                    </button>
                  </div>
                  {t.description && <p className="mt-0.5 line-clamp-1 max-w-2xl text-xs text-muted-foreground">{t.description}</p>}
                </Td>
                <Td className="py-2 text-right whitespace-nowrap">
                  <span className="inline-flex flex-wrap items-center justify-end gap-1.5">
                    {showContext && t.builtin && (
                      <span className="text-xs text-muted-foreground">{domainLabel(t.domain)}</span>
                    )}
                    {t.managementOnly && <Badge tone="warning" title={text.managementHint}>{text.managementOnly}</Badge>}
                    {t.readOnly ? <Badge tone="outline">{text.readOnly}</Badge> : <Badge tone="neutral">{text.writable}</Badge>}
                  </span>
                </Td>
                {hasActions && (
                  <Td className="w-10 py-2 text-right whitespace-nowrap">
                    {!t.builtin && (
                      <RowMenu name={t.name || t.id}>
                        <DropdownMenuItem aria-label={formatMessage(text.edit, { id: t.id })} onSelect={() => onEdit(t)}>
                          <Pencil /> {formatMessage(text.edit, { id: t.id })}
                        </DropdownMenuItem>
                        <DropdownMenuSeparator />
                        <ConfirmRowAction
                          title={formatMessage(text.deleteTitle, { name: t.name || t.id })}
                          description={text.deleteHint}
                          confirmLabel={text.deleteAction}
                          onConfirm={() => onDelete(t)}
                        >
                          <Trash2 /> {formatMessage(text.delete, { id: t.id })}
                        </ConfirmRowAction>
                      </RowMenu>
                    )}
                  </Td>
                )}
              </MenuRow>
            );
          })}
        </tbody>
      </table>
    </div>
  );
}

function ToolGroupCard({
  title,
  count,
  open,
  onToggle,
  leading,
  badge,
  action,
  mono,
  exemptTitle,
  children,
}: {
  title: string;
  count: number;
  open: boolean;
  onToggle: () => void;
  leading?: ReactNode;
  badge?: ReactNode;
  action?: ReactNode;
  mono?: boolean;
  exemptTitle?: boolean;
  children: ReactNode;
}) {
  return (
    <section className="overflow-hidden rounded-card border bg-card">
      <div className="flex items-center gap-2 pr-3.5">
        <h2 className="min-w-0 flex-1">
          <button
            type="button"
            aria-expanded={open}
            onClick={onToggle}
            className="flex w-full items-center gap-2 px-3.5 py-2.5 text-left transition-colors hover:bg-hover/50"
          >
            <ChevronRight aria-hidden className={cn("size-4 shrink-0 text-muted-foreground transition-transform", open && "rotate-90")} />
            {leading}
            <span
              className={cn("truncate text-sm font-medium text-foreground", mono && "font-mono")}
              data-interface-language-exempt={exemptTitle ? "" : undefined}
            >
              {title}
            </span>
            {badge}
          </button>
        </h2>
        {action}
        <span className="tabular text-xs text-muted-foreground">{count}</span>
      </div>
      {open && (
        <div className="border-t border-border-subtle">
          {children}
        </div>
      )}
    </section>
  );
}

export function ToolsPanel() {
  const text = useText();
  const router = useRouter({ warn: false });
  const queryClient = useQueryClient();
  const [query, setQuery] = useState("");
  const [filter, setFilter] = useState<ToolSourceFilter>("all");
  const [expandedOverrides, setExpandedOverrides] = useState<Record<string, boolean>>({});
  const [searchCollapsed, setSearchCollapsed] = useState<{ query: string; map: Record<string, boolean> }>({ query: "", map: {} });
  const [editing, setEditing] = useState<Tool | undefined>();
  const [dialog, setInternalDialog] = useState(false);
  const [viewing, setViewing] = useState<UnifiedRow | undefined>();

  const list = useQuery(toolsListQuery());
  const channelsQuery = useChannels();
  const channelToolsList = useQuery(channelExtensionToolsQuery(""));
  const pluginsList = useQuery(pluginListQuery(true));
  const mcpServersList = useQuery({ ...mcpServersQuery(), retry: false });
  const mcpServers = useMemo(() => mcpServersList.data ?? [], [mcpServersList.data]);
  const mcpDetailQueries = useQueries({
    queries: mcpServers.map((server) => ({
      ...mcpServerDetailQuery(server.id),
      retry: false,
    })),
  });

  const setDialog = (open: boolean) => {
    if (!open) setEditing(undefined);
    setInternalDialog(open);
  };

  const openPluginTools = (pluginName: string, toolName?: string) => {
    void router?.navigate({
      to: "/settings/plugins/installed/$name",
      params: { name: pluginName },
      search: { tab: "tools", ...(toolName ? { tool: toolName } : {}) },
    });
  };

  const remove = async (tool: Tool) => {
    await unwrap(client.DELETE("/api/v1/tools/{id}", { params: { path: { id: tool.id } } }));
    toast.success(text.deleted);
    void queryClient.invalidateQueries({ queryKey: toolKeys.all() });
  };

  const channels = useMemo(() => channelsQuery.data ?? [], [channelsQuery.data]);
  const channelNameByID = useMemo(() => {
    const map = new Map<string, string>();
    for (const c of channels) {
      map.set(c.id, channelLabel(c) || c.id);
    }
    return map;
  }, [channels]);

  const visibleCatalogTools = useMemo(
    () => (list.data ?? []).filter((tool) => !isHiddenDirectTool(tool)),
    [list.data],
  );
  const builtinRows = useMemo<BuiltinRow[]>(
    () => visibleCatalogTools.filter((t) => t.builtin).map((tool) => ({ kind: "builtin", key: `builtin:${tool.id}`, tool })),
    [visibleCatalogTools],
  );
  const customRows = useMemo<CustomRow[]>(
    () => visibleCatalogTools.filter((t) => !t.builtin).map((tool) => ({ kind: "custom", key: `custom:${tool.id}`, tool })),
    [visibleCatalogTools],
  );
  const channelRows = useMemo<ChannelRow[]>(
    () =>
      (channelToolsList.data ?? []).map((tool) => {
        const chID = tool.channelID ?? "";
        const toolName = tool.name ?? "";
        return {
          kind: "channel",
          key: `channel:${chID}:${toolName}`,
          tool,
          channelName: channelNameByID.get(chID) ?? chID,
        };
      }),
    [channelToolsList.data, channelNameByID],
  );
  const pluginRows = useMemo<PluginRow[]>(() => {
    const out: PluginRow[] = [];
    const pkgs: Schemas["http.PluginResp"][] = pluginsList.data ?? [];
    for (const pkg of pkgs) {
      if (!pkg.enabled) continue;
      for (const fn of pkg.tools ?? []) {
        if (fn.agentVisible === false) continue;
        out.push({
          kind: "plugin",
          key: `plugin:${pkg.name}:${fn.name}`,
          fn: {
            key: `plugin:${pkg.name}:${fn.name}`,
            id: fn.name,
            pluginName: pkg.name,
            pluginIcon: pkg.icon as PluginIconSpec | undefined,
            description: fn.description,
            readOnly: Boolean(fn.readOnly),
            inputSchema: fn.inputSchema,
          },
        });
      }
    }
    return out;
  }, [pluginsList.data]);

  const mcpRows = useMemo<MCPRow[]>(() => {
    const out: MCPRow[] = [];
    for (let i = 0; i < mcpServers.length; i += 1) {
      const server = mcpServers[i];
      const detail = mcpDetailQueries[i]?.data as MCPServerDetail | undefined;
      if (!detail?.tools?.length) continue;
      for (const tool of detail.tools) {
        const rawOverride = detail.toolModes?.[tool.name] ?? tool.overrideMode;
        const overrideMode = isMCPMode(rawOverride) ? rawOverride : undefined;
        const effectiveMode = effectiveMCPToolMode(detail.mode, overrideMode);
        out.push({
          kind: "mcp",
          key: `mcp:${server.id}:${tool.name}`,
          server,
          tool,
          canonicalName: `mcp.${server.slug}.${tool.name}`,
          effectiveMode,
          isOverridden: overrideMode !== undefined,
        });
      }
    }
    return out;
  }, [mcpServers, mcpDetailQueries]);

  const domainLabel = (domain?: string) => (domain && domainKeys[domain] ? text[domainKeys[domain]] : text.builtin);

  const normalized = query.trim().toLowerCase();
  const isSearching = normalized.length > 0;

  const matchedBuiltin = useMemo(() => {
    if (!normalized) return builtinRows;
    return builtinRows.filter((row) => {
      const title = shared.toolTitles[row.tool.id] ?? row.tool.name;
      const domain = row.tool.domain && domainKeys[row.tool.domain] ? text[domainKeys[row.tool.domain]] : (row.tool.domain ?? "");
      return [title, row.tool.id, row.tool.description ?? "", domain, row.tool.domain ?? ""].some((v) => v.toLowerCase().includes(normalized));
    });
  }, [builtinRows, normalized, text]);

  const matchedCustom = useMemo(() => {
    if (!normalized) return customRows;
    return customRows.filter((row) =>
      [row.tool.name, row.tool.id, row.tool.description ?? "", row.tool.template ?? "", text.customHttp].some((v) => v.toLowerCase().includes(normalized)),
    );
  }, [customRows, normalized, text]);

  const matchedChannel = useMemo(() => {
    if (!normalized) return channelRows;
    return channelRows.filter((row) =>
      [row.tool.title ?? "", row.tool.name ?? "", row.tool.description ?? "", row.channelName, row.tool.channelID ?? ""].some((v) => v.toLowerCase().includes(normalized)),
    );
  }, [channelRows, normalized]);

  const matchedPlugin = useMemo(() => {
    if (!normalized) return pluginRows;
    return pluginRows.filter((row) =>
      [row.fn.id, row.fn.pluginName, row.fn.description].some((v) => v.toLowerCase().includes(normalized)),
    );
  }, [pluginRows, normalized]);

  const matchedMCP = useMemo(() => {
    if (!normalized) return mcpRows;
    return mcpRows.filter((row) =>
      [row.canonicalName, row.tool.name, row.tool.title ?? "", row.tool.description ?? "", row.server.name, row.server.slug].some((v) =>
        v.toLowerCase().includes(normalized),
      ),
    );
  }, [mcpRows, normalized]);

  const totalChannelGroupCount = useMemo(() => new Set(channelRows.map((r) => r.tool.channelID ?? "")).size, [channelRows]);
  const totalPluginGroupCount = useMemo(() => new Set(pluginRows.map((r) => r.fn.pluginName)).size, [pluginRows]);
  const totalMCPGroupCount = useMemo(() => new Set(mcpRows.map((r) => r.server.id)).size, [mcpRows]);

  const builtinDomainGroups = useMemo(() => {
    const buckets = new Map<string, BuiltinRow[]>();
    for (const row of matchedBuiltin) {
      const key = row.tool.domain && domainKeys[row.tool.domain] ? row.tool.domain : "__other__";
      const arr = buckets.get(key);
      if (arr) arr.push(row);
      else buckets.set(key, [row]);
    }
    const groups: { key: string; label: string; rows: BuiltinRow[] }[] = [];
    for (const domain of DOMAIN_ORDER) {
      const rows = buckets.get(domain);
      if (rows?.length) groups.push({ key: domain, label: text[domainKeys[domain]], rows });
    }
    const other = buckets.get("__other__");
    if (other?.length) groups.push({ key: "__other__", label: text.builtin, rows: other });
    return groups;
  }, [matchedBuiltin, text]);

  const channelGroups = useMemo(() => {
    const map = new Map<string, { channelID: string; channelName: string; online: boolean; rows: ChannelRow[] }>();
    for (const row of matchedChannel) {
      const chID = row.tool.channelID ?? "";
      const existing = map.get(chID);
      if (existing) {
        existing.rows.push(row);
        if (row.tool.online) existing.online = true;
      } else {
        map.set(chID, {
          channelID: chID,
          channelName: row.channelName || text.channel,
          online: Boolean(row.tool.online),
          rows: [row],
        });
      }
    }
    return [...map.values()];
  }, [matchedChannel, text.channel]);

  const pluginGroups = useMemo(() => {
    const map = new Map<string, { pluginName: string; icon?: PluginIconSpec; rows: PluginRow[] }>();
    for (const row of matchedPlugin) {
      const existing = map.get(row.fn.pluginName);
      if (existing) existing.rows.push(row);
      else map.set(row.fn.pluginName, { pluginName: row.fn.pluginName, icon: row.fn.pluginIcon, rows: [row] });
    }
    return [...map.values()];
  }, [matchedPlugin]);

  const mcpGroups = useMemo(() => {
    const map = new Map<string, { server: MCPServer; rows: MCPRow[] }>();
    for (const row of matchedMCP) {
      const existing = map.get(row.server.id);
      if (existing) existing.rows.push(row);
      else map.set(row.server.id, { server: row.server, rows: [row] });
    }
    return [...map.values()];
  }, [matchedMCP]);

  const isGroupOpen = (groupKey: string, defaultOpen: boolean) => {
    if (isSearching) {
      return !(searchCollapsed.query === normalized && searchCollapsed.map[groupKey]);
    }
    return expandedOverrides[groupKey] ?? defaultOpen;
  };

  const toggleGroup = (groupKey: string, defaultOpen: boolean) => {
    if (isSearching) {
      setSearchCollapsed((prev) => {
        const base = prev.query === normalized ? prev.map : {};
        return { query: normalized, map: { ...base, [groupKey]: !base[groupKey] } };
      });
      return;
    }
    setExpandedOverrides((prev) => ({ ...prev, [groupKey]: !(prev[groupKey] ?? defaultOpen) }));
  };

  const filters: { key: ToolSourceFilter; label: string; count: number }[] = [
    { key: "all", label: text.all, count: matchedBuiltin.length + matchedChannel.length + matchedPlugin.length + matchedMCP.length + matchedCustom.length },
    { key: "builtin", label: text.builtin, count: matchedBuiltin.length },
    { key: "channel", label: text.channel, count: matchedChannel.length },
    { key: "plugin", label: text.plugin, count: matchedPlugin.length },
    { key: "mcp", label: text.mcp, count: matchedMCP.length },
    { key: "custom", label: text.customHttp, count: matchedCustom.length },
  ];

  const activeError =
    filter === "channel" ? channelToolsList.error :
    filter === "plugin" ? pluginsList.error :
    filter === "mcp" ? mcpServersList.error :
    list.error;
  const activePending =
    filter === "channel" ? channelToolsList.isPending :
    filter === "plugin" ? pluginsList.isPending :
    filter === "mcp" ? (mcpServersList.isPending || mcpDetailQueries.some((q) => q.isPending)) :
    list.isPending;
  const retryActive = () => {
    if (filter === "channel") void channelToolsList.refetch();
    else if (filter === "plugin") void pluginsList.refetch();
    else if (filter === "mcp") void mcpServersList.refetch();
    else void list.refetch();
  };

  const openEdit = (tool: Tool) => {
    setEditing(tool);
    setDialog(true);
  };

  const renderBody = () => {
    if (filter === "all") {
      const sourceGroups: { key: string; title: string; rows: UnifiedRow[]; defaultOpen: boolean }[] = [
        { key: "all:custom", title: text.customHttp, rows: matchedCustom, defaultOpen: true },
        { key: "all:mcp", title: text.mcp, rows: matchedMCP, defaultOpen: true },
        { key: "all:channel", title: text.channel, rows: matchedChannel, defaultOpen: true },
        { key: "all:plugin", title: text.plugin, rows: matchedPlugin, defaultOpen: true },
        { key: "all:builtin", title: text.builtin, rows: matchedBuiltin, defaultOpen: false },
      ].filter((g) => g.rows.length > 0);

      if (sourceGroups.length === 0) {
        return (
          <div className="rounded-card border bg-card">
            <EmptyState icon={<Wrench />} title={text.empty} />
          </div>
        );
      }

      return (
        <div className="grid gap-3">
          {sourceGroups.map((group) => (
            <ToolGroupCard
              key={group.key}
              title={group.title}
              count={group.rows.length}
              open={isGroupOpen(group.key, group.defaultOpen)}
              onToggle={() => toggleGroup(group.key, group.defaultOpen)}
            >
              <ToolRowsTable
                rows={group.rows}
                text={text}
                showContext
                domainLabel={domainLabel}
                onInspect={setViewing}
                onEdit={openEdit}
                onDelete={remove}
                onOpenPluginTools={openPluginTools}
              />
            </ToolGroupCard>
          ))}
        </div>
      );
    }

    if (filter === "builtin") {
      if (builtinDomainGroups.length === 0) {
        return (
          <div className="rounded-card border bg-card">
            <EmptyState icon={<Wrench />} title={text.empty} />
          </div>
        );
      }
      return (
        <div className="grid gap-3">
          {builtinDomainGroups.map((group) => (
            <section key={group.key} className="overflow-hidden rounded-card border bg-card">
              <div className="flex items-center justify-between gap-2 border-b border-border-subtle bg-muted/30 px-3.5 py-2">
                <h2 className="text-xs font-semibold text-foreground">{group.label}</h2>
                <span className="tabular text-xs text-muted-foreground">{group.rows.length}</span>
              </div>
              <ToolRowsTable
                rows={group.rows}
                text={text}
                showContext={false}
                domainLabel={domainLabel}
                onInspect={setViewing}
                onEdit={openEdit}
                onDelete={remove}
                onOpenPluginTools={openPluginTools}
              />
            </section>
          ))}
        </div>
      );
    }

    if (filter === "channel") {
      if (channelGroups.length === 0) {
        return (
          <div className="rounded-card border bg-card">
            <EmptyState icon={<Wrench />} title={text.empty} />
          </div>
        );
      }
      const defaultOpen = totalChannelGroupCount <= 3;
      return (
        <div className="grid gap-3">
          {channelGroups.map((group) => {
            const key = `channel:${group.channelID}`;
            return (
              <ToolGroupCard
                key={key}
                title={group.channelName}
                count={group.rows.length}
                open={isGroupOpen(key, defaultOpen)}
                onToggle={() => toggleGroup(key, defaultOpen)}
                exemptTitle
                badge={group.online ? undefined : <Badge tone="neutral">{text.offlineSnapshot}</Badge>}
              >
                <ToolRowsTable
                  rows={group.rows}
                  text={text}
                  showContext={false}
                  domainLabel={domainLabel}
                  onInspect={setViewing}
                  onEdit={openEdit}
                  onDelete={remove}
                  onOpenPluginTools={openPluginTools}
                />
              </ToolGroupCard>
            );
          })}
        </div>
      );
    }

    if (filter === "plugin") {
      if (pluginGroups.length === 0) {
        return (
          <div className="rounded-card border bg-card">
            <EmptyState icon={<Wrench />} title={text.empty} />
          </div>
        );
      }
      const defaultOpen = totalPluginGroupCount <= 3;
      return (
        <div className="grid gap-3">
          {pluginGroups.map((group) => {
            const key = `plugin:${group.pluginName}`;
            return (
              <ToolGroupCard
                key={key}
                title={group.pluginName}
                count={group.rows.length}
                open={isGroupOpen(key, defaultOpen)}
                onToggle={() => toggleGroup(key, defaultOpen)}
                leading={<PluginIconTile name={group.pluginName} icon={group.icon} size="sm" className="size-5 rounded-[5px] [&>svg]:size-3" />}
                action={
                  <button
                    type="button"
                    onClick={() => openPluginTools(group.pluginName)}
                    className="shrink-0 text-xs text-primary hover:underline outline-none focus-visible:ring-2 focus-visible:ring-ring"
                  >
                    {text.viewPlugin}
                  </button>
                }
                mono
                exemptTitle
              >
                <ToolRowsTable
                  rows={group.rows}
                  text={text}
                  showContext={false}
                  domainLabel={domainLabel}
                  onInspect={setViewing}
                  onEdit={openEdit}
                  onDelete={remove}
                  onOpenPluginTools={openPluginTools}
                />
              </ToolGroupCard>
            );
          })}
        </div>
      );
    }

    if (filter === "mcp") {
      if (mcpGroups.length === 0) {
        return (
          <div className="rounded-card border bg-card">
            <EmptyState
              icon={<Server />}
              title={text.empty}
              action={
                <Button variant="outline" size="sm" asChild>
                  <Link to="/ai/mcp">{text.manageServer}</Link>
                </Button>
              }
            />
          </div>
        );
      }
      const defaultOpen = totalMCPGroupCount <= 5;
      return (
        <div className="grid gap-3">
          {mcpGroups.map((group) => {
            const key = `mcp:${group.server.id}`;
            const serverScope = mcpScopeBadgeProps(
              isMCPMode(group.server.mode) ? group.server.mode : "on_demand",
              text,
            );
            return (
              <ToolGroupCard
                key={key}
                title={group.server.name}
                count={group.rows.length}
                open={isGroupOpen(key, defaultOpen)}
                onToggle={() => toggleGroup(key, defaultOpen)}
                leading={<Server className="size-4 shrink-0 text-muted-foreground" aria-hidden />}
                badge={<Badge tone={serverScope.tone}>{serverScope.label}</Badge>}
                action={
                  <Link
                    to="/ai/mcp/$serverID"
                    params={{ serverID: group.server.id }}
                    className="shrink-0 text-xs text-primary hover:underline outline-none focus-visible:ring-2 focus-visible:ring-ring"
                  >
                    {text.manageServer}
                  </Link>
                }
                exemptTitle
              >
                <ToolRowsTable
                  rows={group.rows}
                  text={text}
                  showContext={false}
                  domainLabel={domainLabel}
                  onInspect={setViewing}
                  onEdit={openEdit}
                  onDelete={remove}
                  onOpenPluginTools={openPluginTools}
                />
              </ToolGroupCard>
            );
          })}
        </div>
      );
    }

    if (matchedCustom.length === 0) {
      return (
        <div className="rounded-card border bg-card">
          <EmptyState
            icon={<Wrench />}
            title={text.empty}
            action={
              !isSearching ? (
                <Button size="sm" onClick={() => { setEditing(undefined); setDialog(true); }}>
                  <Plus /> {text.create}
                </Button>
              ) : undefined
            }
          />
        </div>
      );
    }

    return (
      <div className="overflow-hidden rounded-card border bg-card">
        <ToolRowsTable
          rows={matchedCustom}
          text={text}
          showContext={false}
          domainLabel={domainLabel}
          onInspect={setViewing}
          onEdit={openEdit}
          onDelete={remove}
          onOpenPluginTools={openPluginTools}
        />
      </div>
    );
  };

  return (
    <div className="grid gap-3">
      <div className="flex flex-wrap items-center gap-2">
        <SearchInput value={query} onChange={setQuery} placeholder={text.searchPlaceholder} className="min-w-44 flex-1 max-w-xs" delay={120} />
        <div role="group" aria-label={text.sourceFilter} className="flex flex-wrap items-center gap-1">
          {filters.map((item) => (
            <button
              key={item.key}
              type="button"
              aria-pressed={filter === item.key}
              onClick={() => setFilter(item.key)}
              className={cn(
                "inline-flex h-7 items-center gap-1 rounded-control border px-2.5 text-xs whitespace-nowrap transition-colors",
                filter === item.key ? "border-foreground/20 bg-hover font-medium text-foreground" : "border-transparent text-muted-foreground hover:bg-hover hover:text-foreground",
              )}
            >
              <span>{item.label}</span>
              <span className="tabular text-faint">{item.count}</span>
            </button>
          ))}
        </div>
        <Button size="sm" className="ml-auto" onClick={() => { setEditing(undefined); setDialog(true); }}>
          <Plus /> {text.create}
        </Button>
      </div>
      {activeError ? (
        <LoadError resource="tools" error={activeError} onRetry={retryActive} />
      ) : activePending ? (
        <Table><tbody><TableSkeleton cols={3} /></tbody></Table>
      ) : (
        renderBody()
      )}
      {dialog && (
        <ToolDialog
          key={editing?.id ?? "new"}
          tool={editing}
          onOpenChange={setDialog}
          onCreated={() => setExpandedOverrides((prev) => (prev["all:custom"] === false ? { ...prev, "all:custom": true } : prev))}
        />
      )}
      <ToolDetail item={viewing} onClose={() => setViewing(undefined)} onOpenPluginTools={openPluginTools} />
    </div>
  );
}
