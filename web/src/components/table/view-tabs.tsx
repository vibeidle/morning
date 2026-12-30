import { useEffect, useLayoutEffect, useMemo, useRef, useState } from "react";
import { useQueries, useQuery } from "@tanstack/react-query";
import { Check, ChevronDown, Copy, Link2, MoreVertical, Plus, SquarePen, Trash2 } from "lucide-react";
import { PluginIcon, type PluginIconSpec } from "@/components/plugins/plugin-icon";
import { Button } from "@/components/ui/button";
import { Dialog, DialogContent, DialogFooter, DialogHeader } from "@/components/ui/dialog";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuLabel,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "@/components/ui/menu";
import { FieldIcon } from "./field-icon";
import { TableSelect } from "./table-select";
import { useOptionalAdmin } from "@/lib/auth";
import { copyTextToClipboard } from "@/lib/clipboard";
import { isPanelMountAccepted, localizePluginTitle, pluginListQuery } from "@/lib/plugins";
import type { LayoutPatch } from "@/lib/workspace-fields";
import { readView, type Table, type View } from "@/lib/workspace-rows";
import { formatMessage } from "@/locales/format-message";
import { useLocale } from "@/locales/runtime";
import { tableText as wt } from "@/locales/workspace";
import { BUILTIN_VIEW_TYPES, getViewTypeIcon, getViewTypeSpec, type BuiltinViewLayout } from "./view-registry";
import { tableKeys } from "./window";
import type { useDefinitionWrites } from "./writes";

const VIEW_MENU_ORDER: readonly BuiltinViewLayout[] = ["table", "board", "calendar", "gantt", "timeline"];
const ORDERED_BUILTIN_TYPES = VIEW_MENU_ORDER
  .map((layout) => BUILTIN_VIEW_TYPES.find((spec) => spec.layout === layout))
  .filter((spec): spec is (typeof BUILTIN_VIEW_TYPES)[number] => Boolean(spec));

const inactiveTabStyle =
  "inline-flex h-[30px] items-center gap-1.5 rounded-t-md px-2.5 text-sm font-medium text-muted-foreground transition-colors hover:bg-hover/70 hover:text-foreground";
const activeTabShellStyle =
  "inline-flex h-[32px] items-center rounded-t-md border border-b-0 border-grid-line bg-background text-primary shadow-[0_1px_0_0_var(--background)]";
const activeTabButtonStyle =
  "inline-flex h-full min-w-0 items-center gap-1.5 pl-2.5 pr-1 text-sm font-medium text-primary";

const moreViews = (count: number) => formatMessage(wt("MoreViews"), { n: count });

export function useViewDefinitions(table: Table, view: View) {
  const otherViews = useQueries({
    queries: table.views
      .filter((item) => item.id !== view.view.id && item.id !== table.defaultView.view.id)
      .map((item) => ({
        queryKey: tableKeys.view(table.id, item.id, item.viewETag),
        queryFn: ({ signal }: { signal: AbortSignal }) => readView(table, item.id, signal, false),
        retry: false,
      })),
  });
  return new Map(
    [table.defaultView, ...otherViews.flatMap((result) => (result.data ? [result.data] : [])), view].map((item) => [
      item.view.id,
      item,
    ]),
  );
}

export function ViewTabs({
  table,
  view,
  definitions,
  tools,
  selectView,
  renameNewView,
  setRenameNewView,
  tabsID,
  manage,
  blockedLeave = false,
}: {
  table: Table;
  view: View;
  definitions?: Map<string, View>;
  tools: ReturnType<typeof useDefinitionWrites>;
  selectView: (id: string) => void;
  renameNewView?: string;
  setRenameNewView: (value?: string) => void;
  tabsID: string;
  manage: boolean;
  blockedLeave?: boolean;
}) {
  const isAdmin = useOptionalAdmin();
  const locale = useLocale();
  const pluginCatalog = useQuery({
    ...pluginListQuery(true),
    enabled: manage && isAdmin,
  });
  const pluginViewPanels = useMemo(() => {
    if (!manage || !isAdmin) return [];
    const items: Array<{
      key: string;
      pluginName: string;
      panelID: string;
      title: string;
      icon?: PluginIconSpec;
    }> = [];
    for (const pkg of pluginCatalog.data ?? []) {
      if (!pkg.enabled || !pkg.ui?.digest) continue;
      for (const panel of pkg.ui.panels ?? []) {
        if (panel.slot !== "table.view" || !isPanelMountAccepted(pkg, panel)) continue;
        items.push({
          key: `${pkg.name}:${panel.id}`,
          pluginName: pkg.name,
          panelID: panel.id,
          title: localizePluginTitle(panel.title || panel.id, panel.titles, locale),
          icon: panel.icon,
        });
      }
    }
    return items;
  }, [manage, isAdmin, pluginCatalog.data, locale]);

  const [rename, setRename] = useState<{ id: string; name: string }>();
  const [menuViewID, setMenuViewID] = useState<string>();
  const menuTriggerRef = useRef<HTMLElement | null>(null);
  const pendingCloseActionRef = useRef<"rename" | "switchLayout" | null>(null);

  const [createDialog, setCreateDialog] = useState<Exclude<BuiltinViewLayout, "table">>();
  const [switchDialog, setSwitchDialog] = useState<{
    target: View;
    layout: Exclude<BuiltinViewLayout, "table" | "timeline">;
  }>();
  const [chosenGroupID, setChosenGroupID] = useState("");
  const [chosenDateID, setChosenDateID] = useState("");
  const [chosenEndDateID, setChosenEndDateID] = useState("");

  const renameRef = useRef<HTMLInputElement>(null);
  const strip = useRef<HTMLDivElement>(null);
  const measurements = useRef<HTMLDivElement>(null);
  const addRef = useRef<HTMLButtonElement>(null);
  const [hidden, setHidden] = useState<string[]>([]);
  const activeID = view.view.id;
  const editingID = rename?.id;

  const selectFields = table.fields.filter((field) => field.kind === "select" && !field.config.multiple);
  const dateFields = table.fields.filter((field) => ["date", "createdAt", "updatedAt"].includes(field.kind));

  useLayoutEffect(() => {
    const bar = strip.current;
    const sizing = measurements.current;
    if (!bar || !sizing) return;
    const measure = () => {
      const width = bar.clientWidth;
      if (!width) return;
      const gap = Number.parseFloat(getComputedStyle(bar).columnGap) || 0;
      const widths = Array.from(sizing.children, (node) => node.getBoundingClientRect().width + gap);
      const addWidth = manage ? (addRef.current?.getBoundingClientRect().width ?? 92) + gap + 4 : 0;
      const moreWidth = (widths[table.views.length] ?? 0) + 4;
      const tabs = table.views.map((item, index) => ({
        id: item.id,
        width: item.id === editingID ? 148 + gap : widths[index],
      }));
      let next: string[] = [];
      if (tabs.reduce((total, tab) => total + tab.width, addWidth) > width + gap) {
        let available = width + gap - addWidth - moreWidth;
        for (const tab of tabs.filter((item) => item.id === activeID || item.id === editingID)) {
          available -= tab.width;
        }
        next = tabs.flatMap((tab) => {
          if (tab.id === activeID || tab.id === editingID) return [];
          if (tab.width > available) return [tab.id];
          available -= tab.width;
          return [];
        });
      }
      setHidden((previous) =>
        previous.length === next.length && previous.every((id, index) => id === next[index]) ? previous : next,
      );
    };
    measure();
    if (typeof ResizeObserver === "undefined") return;
    const observer = new ResizeObserver(measure);
    observer.observe(bar);
    observer.observe(sizing);
    return () => observer.disconnect();
  }, [table.views, activeID, editingID, manage]);

  useEffect(() => {
    if (renameNewView && renameNewView !== view.view.id) {
      setRename({ id: view.view.id, name: view.view.name });
      setRenameNewView();
    }
  }, [renameNewView, setRenameNewView, view.view.id, view.view.name]);

  useEffect(() => {
    renameRef.current?.focus();
    renameRef.current?.select();
  }, [rename?.id]);

  useEffect(() => {
    setMenuViewID(undefined);
    setSwitchDialog(undefined);
  }, [table.id, view.view.id, view.view.layout]);

  function openTabMenu(id: string, trigger: HTMLElement | null) {
    menuTriggerRef.current = trigger;
    setMenuViewID(id);
  }

  function create() {
    if (tools.busy) return;
    setRenameNewView(view.view.id);
    tools.createView(undefined, false);
  }

  function createPluginView(pluginName: string, panelID: string, title: string) {
    if (tools.busy) return;
    const used = new Set(table.views.map((v) => v.name));
    let candidate = title;
    let suffix = 2;
    while (used.has(candidate)) {
      candidate = `${title} ${suffix++}`;
    }
    tools.createView(candidate, false, undefined, {
      layout: "plugin",
      pluginPackage: pluginName,
      pluginPanelID: panelID,
    });
  }

  function prepareLensFieldDefaults(
    layout: Exclude<BuiltinViewLayout, "table">,
    existing?: View["view"],
  ) {
    const primaryDate = dateFields.find((field) => field.kind === "date") ?? dateFields[0];
    const secondDate = dateFields.find((field) => field.kind === "date" && field.id !== primaryDate?.id);
    const validExistingGroup =
      existing?.groupByFieldID && selectFields.some((f) => f.id === existing.groupByFieldID)
        ? existing.groupByFieldID
        : "";
    const validExistingDate =
      existing?.dateFieldID && dateFields.some((f) => f.id === existing.dateFieldID)
        ? existing.dateFieldID
        : "";
    const validExistingEndDate =
      existing?.endDateFieldID && dateFields.some((f) => f.id === existing.endDateFieldID)
        ? existing.endDateFieldID
        : "";

    if (layout === "board") {
      setChosenGroupID(validExistingGroup || selectFields[0]?.id || "");
      setChosenDateID("");
      setChosenEndDateID("");
    } else if (layout === "timeline") {
      setChosenGroupID("");
      setChosenDateID(validExistingDate || dateFields.find((field) => field.kind === "date")?.id || "");
      setChosenEndDateID("");
    } else if (layout === "calendar") {
      setChosenGroupID("");
      setChosenDateID(validExistingDate || primaryDate?.id || "");
      setChosenEndDateID(validExistingEndDate || secondDate?.id || "");
    } else {
      setChosenGroupID(validExistingGroup);
      setChosenDateID(validExistingDate || primaryDate?.id || "");
      setChosenEndDateID(validExistingEndDate || secondDate?.id || "");
    }
  }

  function openCreateLens(layout: Exclude<BuiltinViewLayout, "table">) {
    if (tools.busy) return;
    prepareLensFieldDefaults(layout);
    setCreateDialog(layout);
  }

  function openSwitchLayout(target: View, layout: Exclude<BuiltinViewLayout, "table" | "timeline">) {
    if (tools.busy || blockedLeave) return;
    prepareLensFieldDefaults(layout, target.view);
    setSwitchDialog({ target, layout });
  }

  const activeDialogLayout = switchDialog?.layout ?? createDialog;
  const activeDialogSpec = activeDialogLayout ? getViewTypeSpec(activeDialogLayout) : undefined;
  const dialogDisabled =
    tools.busy ||
    (activeDialogSpec?.groupByField === "required" && !chosenGroupID) ||
    (activeDialogSpec?.dateField === "required" && !chosenDateID);

  function submitCreateLens() {
    if (!createDialog || dialogDisabled) return;
    setRenameNewView(view.view.id);
    if (createDialog === "board") {
      tools.createView(undefined, false, view, { layout: "board", groupByFieldID: chosenGroupID });
    } else if (createDialog === "timeline") {
      tools.createView(undefined, false, view, {
        layout: "timeline",
        ...(chosenDateID ? { dateFieldID: chosenDateID } : {}),
      });
    } else if (createDialog === "calendar") {
      tools.createView(undefined, false, view, {
        layout: "calendar",
        dateFieldID: chosenDateID,
        ...(chosenEndDateID ? { endDateFieldID: chosenEndDateID } : {}),
        calendarMode: "month",
      });
    } else {
      tools.createView(undefined, false, view, {
        layout: "gantt",
        dateFieldID: chosenDateID,
        ...(chosenEndDateID ? { endDateFieldID: chosenEndDateID } : {}),
        ...(chosenGroupID ? { groupByFieldID: chosenGroupID } : {}),
        ganttScale: "month",
        ganttRowMode: "all_rows",
      });
    }
    setCreateDialog(undefined);
  }

  function submitSwitchLayout() {
    if (!switchDialog || dialogDisabled || blockedLeave) return;
    const { target, layout } = switchDialog;
    let patch: LayoutPatch;
    if (layout === "board") {
      patch = { layout: "board", groupByFieldID: chosenGroupID };
    } else if (layout === "calendar") {
      patch = {
        layout: "calendar",
        dateFieldID: chosenDateID,
        ...(chosenEndDateID ? { endDateFieldID: chosenEndDateID } : {}),
        calendarMode: target.view.calendarMode || "month",
      };
    } else {
      patch = {
        layout: "gantt",
        dateFieldID: chosenDateID,
        ...(chosenEndDateID ? { endDateFieldID: chosenEndDateID } : {}),
        ...(chosenGroupID ? { groupByFieldID: chosenGroupID } : {}),
        ganttScale: target.view.ganttScale || "month",
        ganttRowMode: target.view.ganttRowMode || "all_rows",
      };
    }
    tools.patchView(patch, target);
    setSwitchDialog(undefined);
  }

  function saveName() {
    if (!rename || tools.busy) return;
    const name = rename.name.trim();
    const target = rename.id === view.view.id ? view : definitions?.get(rename.id);
    if (name && target && name !== target.view.name) tools.patchView({ name }, target);
    setRename(undefined);
  }

  const viewContents = (item: Table["views"][number], labelClassName = "max-w-40 min-w-0 truncate") => {
    const definition = definitions?.get(item.id)?.view ?? (activeID === item.id ? view.view : undefined);
    const Icon = getViewTypeIcon(definition);
    return (
      <>
        <Icon aria-hidden="true" className="size-3.5 shrink-0" />
        <span className={labelClassName}>{item.name}</span>
      </>
    );
  };

  const hiddenIDs = new Set(hidden.filter((id) => id !== activeID && id !== editingID));
  const overflow = table.views.filter((item) => hiddenIDs.has(item.id));

  const copyViewLink = (id: string) => {
    void copyTextToClipboard(
      `${location.origin}/workspace?nodeID=${encodeURIComponent(table.id)}&view=${encodeURIComponent(id)}`,
    ).catch(() => undefined);
  };

  return (
    <>
      <div
        data-view-tabs-bar=""
        className="flex h-[38px] min-w-0 shrink-0 items-end border-b border-grid-line bg-muted/40 px-2 dark:bg-muted/25"
      >
        <div
          ref={strip}
          className="relative flex h-full min-w-0 flex-1 items-end gap-0.5 overflow-hidden"
          role="tablist"
          aria-label={wt("Views")}
        >
          <div aria-hidden="true" className="pointer-events-none invisible absolute inset-0 overflow-hidden">
            <div ref={measurements} className="flex w-max items-end whitespace-nowrap">
              {table.views.map((item) => (
                <span
                  key={item.id}
                  className={item.id === activeID ? `${activeTabShellStyle} px-2.5` : inactiveTabStyle}
                >
                  {viewContents(item)}
                  {item.id === activeID && <span className="ml-1 inline-block size-5" />}
                </span>
              ))}
              <span className="inline-flex h-7 items-center gap-1 px-2 text-xs font-medium">
                {moreViews(table.views.length)}
                <ChevronDown className="size-3" />
              </span>
            </div>
          </div>

          {table.views
            .filter((item) => !hiddenIDs.has(item.id))
            .map((item) => {
              const selected = activeID === item.id;
              const targetView = item.id === view.view.id ? view : definitions?.get(item.id);
              const isMenuOpen = menuViewID === item.id;
              const identity = {
                id: `${tabsID}-${item.id}`,
                role: "tab" as const,
                "aria-selected": selected,
                "aria-controls": selected ? `${tabsID}-panel` : undefined,
              };

              return (
                <div
                  key={item.id}
                  data-view-tab={item.id}
                  className={`relative inline-flex min-w-0 items-end ${
                    selected || editingID === item.id ? "max-w-full" : "shrink-0"
                  }`}
                >
                  {manage && rename?.id === item.id ? (
                    <input
                      ref={renameRef}
                      {...identity}
                      aria-label={wt("RenameView")}
                      value={rename.name}
                      onChange={(event) => setRename({ ...rename, name: event.target.value })}
                      onBlur={saveName}
                      onKeyDown={(event) => {
                        if (event.key === "Enter") {
                          event.preventDefault();
                          event.currentTarget.blur();
                        }
                        if (event.key === "Escape") {
                          event.preventDefault();
                          setRename(undefined);
                        }
                      }}
                      className="mb-0.5 h-7 w-36 min-w-0 rounded-control border border-primary bg-background px-2 text-sm outline-none ring-2 ring-ring/30"
                    />
                  ) : selected ? (
                    <div className={`${activeTabShellStyle} max-w-full min-w-0`}>
                      <button
                        type="button"
                        {...identity}
                        onDoubleClick={() => {
                          if (manage && !tools.busy) {
                            setRename({ id: item.id, name: item.name });
                          }
                        }}
                        onContextMenu={(event) => {
                          event.preventDefault();
                          openTabMenu(item.id, event.currentTarget);
                        }}
                        onKeyDown={(event) => {
                          if (event.key === "F10" && event.shiftKey) {
                            event.preventDefault();
                            openTabMenu(item.id, event.currentTarget);
                          }
                        }}
                        className={activeTabButtonStyle}
                      >
                        {viewContents(item)}
                      </button>
                      <button
                        type="button"
                        data-view-tab-menu-trigger=""
                        aria-label={wt("ViewSettings")}
                        title={wt("ViewSettings")}
                        aria-haspopup="menu"
                        aria-expanded={isMenuOpen}
                        onClick={(event) => {
                          event.stopPropagation();
                          openTabMenu(item.id, event.currentTarget);
                        }}
                        className="mr-1 inline-flex size-5 shrink-0 items-center justify-center rounded-sm text-muted-foreground transition-colors hover:bg-hover hover:text-foreground"
                      >
                        <MoreVertical className="size-3.5" aria-hidden />
                      </button>
                    </div>
                  ) : (
                    <button
                      type="button"
                      {...identity}
                      aria-haspopup={manage ? "menu" : undefined}
                      onClick={() => selectView(item.id)}
                      onContextMenu={(event) => {
                        event.preventDefault();
                        openTabMenu(item.id, event.currentTarget);
                      }}
                      onKeyDown={(event) => {
                        if (event.key === "Enter") {
                          event.preventDefault();
                          selectView(item.id);
                        }
                        if (event.key === "F10" && event.shiftKey) {
                          event.preventDefault();
                          openTabMenu(item.id, event.currentTarget);
                        }
                      }}
                      className={`${inactiveTabStyle} max-w-full min-w-0 overflow-hidden mb-0.5`}
                    >
                      {viewContents(item)}
                    </button>
                  )}

                  {isMenuOpen && (
                    <DropdownMenu
                      open
                      onOpenChange={(open) => {
                        if (!open) setMenuViewID(undefined);
                      }}
                    >
                      <DropdownMenuTrigger asChild>
                        <span aria-hidden="true" className="pointer-events-none absolute inset-x-0 bottom-0 h-px" />
                      </DropdownMenuTrigger>
                      <DropdownMenuContent
                        align="start"
                        sideOffset={4}
                        className="w-56 p-1"
                        onCloseAutoFocus={(event) => {
                          if (pendingCloseActionRef.current) {
                            event.preventDefault();
                            pendingCloseActionRef.current = null;
                            return;
                          }
                          if (rename?.id || switchDialog || tools.panel) {
                            event.preventDefault();
                            return;
                          }
                          event.preventDefault();
                          menuTriggerRef.current?.focus({ preventScroll: true });
                        }}
                      >
                        {manage && targetView ? (
                          <>
                            <DropdownMenuLabel>{wt("ViewSettings")}</DropdownMenuLabel>
                            <DropdownMenuItem
                              disabled={tools.busy}
                              onSelect={() => {
                                pendingCloseActionRef.current = "rename";
                                setRename({ id: targetView.view.id, name: targetView.view.name });
                              }}
                            >
                              <SquarePen />
                              {wt("RenameView")}
                            </DropdownMenuItem>
                            <DropdownMenuSeparator />
                            <DropdownMenuLabel>{wt("SwitchViewType")}</DropdownMenuLabel>
                            {ORDERED_BUILTIN_TYPES.map((spec) => {
                              const Icon = spec.icon;
                              const isCurrent = targetView.view.layout === spec.layout;
                              return (
                                <DropdownMenuItem
                                  key={spec.layout}
                                  disabled={tools.busy || blockedLeave || isCurrent}
                                  onSelect={() => {
                                    if (spec.layout === "table" || spec.layout === "timeline") {
                                      tools.patchView({ layout: spec.layout }, targetView);
                                    } else {
                                      pendingCloseActionRef.current = "switchLayout";
                                      openSwitchLayout(targetView, spec.layout);
                                    }
                                  }}
                                >
                                  <Icon />
                                  <span>{wt(spec.newLabelKey)}</span>
                                  {isCurrent && <Check className="ml-auto size-3.5 text-primary" aria-hidden />}
                                </DropdownMenuItem>
                              );
                            })}
                            <DropdownMenuSeparator />
                            <DropdownMenuItem
                              disabled={tools.busy || targetView.status !== "ready"}
                              onSelect={() => tools.createView(undefined, true, targetView)}
                            >
                              <Copy />
                              {wt("DuplicateView")}
                            </DropdownMenuItem>
                            <DropdownMenuItem onSelect={() => copyViewLink(targetView.view.id)}>
                              <Link2 />
                              {wt("CopyViewLink")}
                            </DropdownMenuItem>
                            <DropdownMenuItem
                              disabled={tools.busy || table.views.length < 2}
                              destructive
                              onSelect={() => tools.confirmDeleteView(targetView)}
                            >
                              <Trash2 />
                              {wt("DeleteViewAction")}
                            </DropdownMenuItem>
                          </>
                        ) : (
                          <DropdownMenuItem onSelect={() => copyViewLink(item.id)}>
                            <Link2 />
                            {wt("CopyViewLink")}
                          </DropdownMenuItem>
                        )}
                      </DropdownMenuContent>
                    </DropdownMenu>
                  )}
                </div>
              );
            })}

          {overflow.length > 0 && (
            <DropdownMenu>
              <DropdownMenuTrigger asChild>
                <Button
                  size="sm"
                  variant="ghost"
                  className="mb-0.5 h-7 shrink-0 gap-1 px-2 whitespace-nowrap text-xs text-muted-foreground"
                >
                  {moreViews(overflow.length)}
                  <ChevronDown className="size-3 shrink-0" />
                </Button>
              </DropdownMenuTrigger>
              <DropdownMenuContent
                align="start"
                className="max-h-(--radix-dropdown-menu-content-available-height) max-w-[min(22rem,var(--radix-dropdown-menu-content-available-width))] overflow-y-auto"
              >
                {overflow.map((item) => (
                  <DropdownMenuItem key={item.id} onSelect={() => selectView(item.id)}>
                    {viewContents(item, "min-w-0 wrap-anywhere")}
                  </DropdownMenuItem>
                ))}
              </DropdownMenuContent>
            </DropdownMenu>
          )}

          {manage && (
            <DropdownMenu>
              <DropdownMenuTrigger asChild>
                <Button
                  ref={addRef}
                  size="sm"
                  variant="ghost"
                  className="mb-0.5 ml-0.5 h-7 shrink-0 gap-1 px-2 text-xs font-medium text-muted-foreground hover:text-foreground"
                  aria-label={wt("NewView")}
                  title={wt("NewView")}
                  disabled={tools.busy}
                >
                  <Plus className="size-3.5" aria-hidden />
                  <span>{wt("NewView")}</span>
                </Button>
              </DropdownMenuTrigger>
              <DropdownMenuContent align="start" className="w-52 p-1">
                <DropdownMenuLabel>{wt("BasicViews")}</DropdownMenuLabel>
                {ORDERED_BUILTIN_TYPES.map((spec) => {
                  const Icon = spec.icon;
                  return (
                    <DropdownMenuItem
                      key={spec.layout}
                      onSelect={() => (spec.layout === "table" ? create() : openCreateLens(spec.layout))}
                    >
                      <Icon />
                      {wt(spec.newLabelKey)}
                    </DropdownMenuItem>
                  );
                })}
                {isAdmin && pluginViewPanels.length > 0 && (
                  <>
                    <DropdownMenuSeparator />
                    <DropdownMenuLabel>{wt("PluginViewsSection")}</DropdownMenuLabel>
                    {pluginViewPanels.map((item) => (
                      <DropdownMenuItem
                        key={item.key}
                        onSelect={() => createPluginView(item.pluginName, item.panelID, item.title)}
                      >
                        <PluginIcon icon={item.icon} className="size-3.5 shrink-0" />
                        <span>{item.title}</span>
                      </DropdownMenuItem>
                    ))}
                  </>
                )}
              </DropdownMenuContent>
            </DropdownMenu>
          )}
        </div>
      </div>

      {activeDialogLayout && activeDialogSpec && (
        <Dialog
          open
          onOpenChange={(open) => {
            if (!open) {
              setCreateDialog(undefined);
              setSwitchDialog(undefined);
            }
          }}
        >
          <DialogContent closeLabel={wt("Close")}>
            <DialogHeader
              title={switchDialog ? `${wt("SwitchViewType")} · ${wt(activeDialogSpec.newLabelKey)}` : wt(activeDialogSpec.newLabelKey)}
            />
            <div className="space-y-3">
              {activeDialogSpec.groupByField === "required" &&
                (selectFields.length === 0 ? (
                  <p className="text-sm text-muted-foreground">{wt("NoSelectFieldsForBoard")}</p>
                ) : (
                  <div className="grid gap-1.5">
                    <span className="text-sm font-medium">{wt("GroupByField")}</span>
                    <TableSelect
                      aria-label={wt("GroupByField")}
                      value={chosenGroupID}
                      options={selectFields.map((field) => ({
                        value: field.id,
                        label: field.name,
                        icon: <FieldIcon kind={field.kind} className="size-3.5" />,
                      }))}
                      onChange={setChosenGroupID}
                    />
                  </div>
                ))}
              {activeDialogSpec.dateField !== "forbidden" &&
                (activeDialogSpec.dateField === "required" && dateFields.length === 0 ? (
                  <p className="text-sm text-muted-foreground">{wt("NoDateFieldsForView")}</p>
                ) : (
                  <div className="grid gap-1.5">
                    <span className="text-sm font-medium">
                      {activeDialogSpec.endDateField !== "forbidden" ? wt("StartDateField") : wt("DateField")}
                    </span>
                    <TableSelect
                      aria-label={activeDialogSpec.endDateField !== "forbidden" ? wt("StartDateField") : wt("DateField")}
                      value={chosenDateID}
                      options={[
                        ...(activeDialogSpec.dateField === "optional"
                          ? [{ value: "", label: wt("DateFieldDefault") }]
                          : []),
                        ...dateFields.map((field) => ({
                          value: field.id,
                          label: field.name,
                          icon: <FieldIcon kind={field.kind} className="size-3.5" />,
                        })),
                      ]}
                      onChange={setChosenDateID}
                    />
                  </div>
                ))}
              {activeDialogSpec.endDateField === "optional" && dateFields.length > 0 && (
                <div className="grid gap-1.5">
                  <span className="text-sm font-medium">{wt("EndDateField")}</span>
                  <TableSelect
                    aria-label={wt("EndDateField")}
                    value={chosenEndDateID}
                    options={[
                      { value: "", label: wt("EndDateFieldNone") },
                      ...dateFields.map((field) => ({
                        value: field.id,
                        label: field.name,
                        icon: <FieldIcon kind={field.kind} className="size-3.5" />,
                      })),
                    ]}
                    onChange={setChosenEndDateID}
                  />
                </div>
              )}
              {activeDialogSpec.groupByField === "optional" && selectFields.length > 0 && (
                <div className="grid gap-1.5">
                  <span className="text-sm font-medium">{wt("GroupByField")}</span>
                  <TableSelect
                    aria-label={wt("GroupByField")}
                    value={chosenGroupID}
                    options={[
                      { value: "", label: wt("GroupByFieldNone") },
                      ...selectFields.map((field) => ({
                        value: field.id,
                        label: field.name,
                        icon: <FieldIcon kind={field.kind} className="size-3.5" />,
                      })),
                    ]}
                    onChange={setChosenGroupID}
                  />
                </div>
              )}
            </div>
            <DialogFooter>
              <Button
                type="button"
                variant="outline"
                onClick={() => {
                  setCreateDialog(undefined);
                  setSwitchDialog(undefined);
                }}
              >
                {wt("Cancel")}
              </Button>
              <Button
                type="button"
                disabled={dialogDisabled}
                onClick={switchDialog ? submitSwitchLayout : submitCreateLens}
              >
                {wt("Confirm")}
              </Button>
            </DialogFooter>
          </DialogContent>
        </Dialog>
      )}
    </>
  );
}
