import { useEffect, useMemo, useRef, useState, type DragEvent, type KeyboardEvent } from "react";
import {
  ArrowDown,
  ArrowUp,
  Check,
  Columns2,
  FileText,
  GripVertical,
  Maximize2,
  MoreHorizontal,
  PanelRight,
  Plus,
  Rows2,
  Search,
  Settings2,
  Trash2,
  X,
} from "lucide-react";
import { Button } from "@/components/ui/button";
import { Dialog, DialogContent, DialogFooter, DialogHeader } from "@/components/ui/dialog";
import { Input, Switch } from "@/components/ui/form";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuLabel,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "@/components/ui/menu";
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/menu";
import { workspaceLocale } from "@/locales/workspace";
import { tableText as wt } from "@/locales/workspace";
import type { WorkspaceRefs } from "@/lib/workspace-refs";
import { referenceKind, rowTitle, type FieldInfo, type Row, type Table } from "@/lib/workspace-rows";
import { cellFace, displayCellValue, optionKind } from "./cell-surface";
import { FieldIcon } from "./field-icon";
import { TableSelect } from "./table-select";
import {
  buildRecordPagePreset,
  effectiveRecordPageMode,
  normalizeSection,
  resolveRecordPageTitleField,
  toRecordPageInput,
  type RecordPageAlign,
  type RecordPageConfig,
  type RecordPageConfigInput,
  type RecordPageDirection,
  type RecordPageLabelPosition,
  type RecordPageMode,
  type RecordPagePreset,
  type RecordPageSection,
  type RecordPageSectionTitleSize,
  type RecordPageTitleSize,
  type RecordPageTone,
} from "./record-page";

export function sectionToneClass(tone: RecordPageTone, bordered: boolean): string {
  if (tone === "muted") return "bg-muted/45";
  if (tone === "blue") return "bg-option-6-bg/70";
  if (tone === "warm") return "bg-warning-soft/70";
  return bordered ? "bg-card/50" : "bg-transparent";
}

export function sectionTitleSizeClass(size: RecordPageSectionTitleSize): string {
  if (size === "sm") return "text-xs font-semibold";
  if (size === "lg") return "text-base font-semibold";
  return "text-sm font-semibold";
}

type DesignerSelection =
  | { kind: "page" }
  | { kind: "section"; sectionID: string }
  | { kind: "field"; sectionID: string; fieldID: string };

type DragPayload =
  | { kind: "section"; sectionID: string }
  | { kind: "field"; fromSectionID: string; fieldID: string };

function createInitialDraft(table: Table): RecordPageConfig {
  const existing = table.recordPage;
  if (existing?.sections && existing.sections.length > 0) {
    return {
      mode: effectiveRecordPageMode(existing),
      preset: existing.preset,
      titleFieldID: existing.titleFieldID,
      titleSize: existing.titleSize === "large" ? "large" : "default",
      followViewHidden: !!existing.followViewHidden,
      showBacklinks: existing.showBacklinks ?? true,
      showPlugins: existing.showPlugins ?? true,
      sections: existing.sections.map((sec) => {
        const norm = normalizeSection(sec);
        return {
          id: norm.id,
          title: norm.title,
          showTitle: norm.showTitle,
          titleSize: norm.titleSize,
          direction: norm.direction,
          ...(norm.direction === "horizontal" ? { align: norm.align } : {}),
          columns: norm.columns,
          labelPosition: norm.labelPosition,
          showFieldName: norm.showFieldName,
          showFieldIcon: norm.showFieldIcon,
          tone: norm.tone,
          bordered: norm.bordered,
          collapsed: norm.collapsed,
          fieldIDs: norm.fieldIDs,
        };
      }),
    };
  }
  const preset = buildRecordPagePreset(table, "single_column");
  return {
    ...preset,
    mode: effectiveRecordPageMode(existing),
    titleFieldID: existing?.titleFieldID,
    titleSize: existing?.titleSize === "large" ? "large" : "default",
    followViewHidden: !!existing?.followViewHidden,
    showBacklinks: existing?.showBacklinks ?? true,
    showPlugins: existing?.showPlugins ?? true,
  };
}

function nextUniqueSectionID(sections: readonly RecordPageSection[]): string {
  const existing = new Set(sections.map((sec) => sec.id));
  let seq = sections.length + 1;
  while (existing.has(`sec_${seq}`)) seq++;
  return `sec_${seq}`;
}

function LiveFieldPreview({
  field,
  row,
  refs,
  locale,
}: {
  field: FieldInfo;
  row?: Row;
  refs?: WorkspaceRefs;
  locale: string;
}) {
  const value = row?.values[field.id];
  const face = cellFace(field, value, refs, undefined, true, true, undefined, locale);
  const rendered =
    face && field.kind !== "checkbox" && ((!optionKind(field) && !referenceKind(field.kind)) || value != null)
      ? face
      : displayCellValue(field, value, locale);
  if (field.kind === "checkbox") {
    return <div className="pointer-events-none flex min-h-6 items-center">{face}</div>;
  }
  return (
    <div className="pointer-events-none min-h-6 min-w-0 text-sm text-foreground whitespace-pre-wrap wrap-anywhere">
      {rendered || <span className="text-muted-foreground">{wt("NotSet")}</span>}
    </div>
  );
}

export function RecordPageDesigner({
  table,
  row,
  refs,
  locale = workspaceLocale(),
  saving = false,
  onSave,
  onClose,
}: {
  table: Table;
  row?: Row;
  refs?: WorkspaceRefs;
  locale?: string;
  saving?: boolean;
  onSave: (
    next: RecordPageConfigInput | null,
    onCommitted: () => void,
    onFailed?: (message: string) => void,
  ) => void;
  onClose: () => void;
}) {
  const [initialState] = useState(() => {
    const initialDraft = createInitialDraft(table);
    return {
      draft: initialDraft,
      snapshot: JSON.stringify(toRecordPageInput(initialDraft)),
      hadSavedConfig: Boolean(table.recordPage),
    };
  });
  const [draft, setDraft] = useState<RecordPageConfig>(initialState.draft);
  const [resetToDefault, setResetToDefault] = useState(false);
  const [saveError, setSaveError] = useState<string>();
  const [confirmDiscardOpen, setConfirmDiscardOpen] = useState(false);
  const [selection, setSelection] = useState<DesignerSelection>({ kind: "page" });
  const [narrowInspectorOpen, setNarrowInspectorOpen] = useState(false);
  const [componentMenuOpen, setComponentMenuOpen] = useState(false);
  const [componentSearch, setComponentSearch] = useState("");
  const [sectionAddFieldID, setSectionAddFieldID] = useState<string>();
  const [sectionFieldSearch, setSectionFieldSearch] = useState("");
  const dragRef = useRef<DragPayload | null>(null);
  const rootRef = useRef<HTMLDivElement>(null);

  useEffect(() => {
    rootRef.current?.focus({ preventScroll: true });
  }, []);

  const fieldByID = useMemo(() => new Map(table.fields.map((field) => [field.id, field])), [table.fields]);
  const sections = draft.sections ?? [];

  const placedFieldToSection = useMemo(() => {
    const map = new Map<string, string>();
    for (const sec of sections) {
      for (const fid of sec.fieldIDs ?? []) {
        map.set(fid, sec.id);
      }
    }
    return map;
  }, [sections]);

  const titleField = useMemo(() => resolveRecordPageTitleField(table, draft), [table, draft]);
  const titlePreviewText = (() => {
    if (!row) return wt("Untitled");
    if (titleField) {
      const text = displayCellValue(titleField, row.values[titleField.id], locale);
      if (text) return text;
    }
    return rowTitle(table, row, wt("Untitled"), refs);
  })();

  const filteredComponents = useMemo(() => {
    const q = componentSearch.trim().toLowerCase();
    if (!q) return table.fields;
    return table.fields.filter(
      (field) => field.name.toLowerCase().includes(q) || field.kind.toLowerCase().includes(q),
    );
  }, [componentSearch, table.fields]);

  const filteredSectionFields = useMemo(() => {
    const q = sectionFieldSearch.trim().toLowerCase();
    if (!q) return table.fields;
    return table.fields.filter(
      (field) => field.name.toLowerCase().includes(q) || field.kind.toLowerCase().includes(q),
    );
  }, [sectionFieldSearch, table.fields]);

  function mutateDraft(updater: (prev: RecordPageConfig) => RecordPageConfig) {
    setResetToDefault(false);
    setDraft(updater);
  }

  function updateSection(sectionID: string, updater: (sec: RecordPageSection) => RecordPageSection) {
    mutateDraft((prev) => ({
      ...prev,
      sections: (prev.sections ?? []).map((sec) => (sec.id === sectionID ? updater(sec) : sec)),
    }));
  }

  function addSection(kind: "horizontal" | "vertical" | "body", initialFieldIDs: string[] = []) {
    if (sections.length >= 20) return;
    const id = nextUniqueSectionID(sections);
    const nextSection: RecordPageSection =
      kind === "horizontal"
        ? {
            id,
            title: "",
            showTitle: false,
            titleSize: "md",
            direction: "horizontal",
            align: "left",
            columns: 1,
            labelPosition: "side",
            showFieldName: true,
            showFieldIcon: true,
            tone: "muted",
            bordered: true,
            fieldIDs: initialFieldIDs,
          }
        : kind === "body"
          ? {
              id,
              title: "",
              showTitle: false,
              titleSize: "md",
              direction: "vertical",
              columns: 1,
              labelPosition: "top",
              showFieldName: true,
              showFieldIcon: true,
              tone: "none",
              bordered: true,
              fieldIDs: initialFieldIDs,
            }
          : {
              id,
              title: wt("RecordPageDefaultSection"),
              showTitle: true,
              titleSize: "md",
              direction: "vertical",
              columns: 1,
              labelPosition: "side",
              showFieldName: true,
              showFieldIcon: true,
              tone: "none",
              bordered: true,
              fieldIDs: initialFieldIDs,
            };
    mutateDraft((prev) => ({
      ...prev,
      sections: [
        ...(prev.sections ?? []).map((sec) => ({
          ...sec,
          fieldIDs: (sec.fieldIDs ?? []).filter((fid) => !initialFieldIDs.includes(fid)),
        })),
        nextSection,
      ],
    }));
    setSelection({ kind: "section", sectionID: id });
  }

  function addFieldToSection(sectionID: string, fieldID: string) {
    mutateDraft((prev) => ({
      ...prev,
      sections: (prev.sections ?? []).map((sec) => {
        const cleaned = (sec.fieldIDs ?? []).filter((fid) => fid !== fieldID);
        if (sec.id === sectionID) {
          return { ...sec, fieldIDs: [...cleaned, fieldID] };
        }
        return { ...sec, fieldIDs: cleaned };
      }),
    }));
    setSelection({ kind: "section", sectionID });
  }

  function addFieldFromComponentMenu(fieldID: string) {
    const existingSection = placedFieldToSection.get(fieldID);
    if (selection.kind === "section" || selection.kind === "field") {
      if (existingSection === selection.sectionID) {
        setComponentMenuOpen(false);
        return;
      }
      addFieldToSection(selection.sectionID, fieldID);
      setComponentMenuOpen(false);
      return;
    }
    if (existingSection) {
      setSelection({ kind: "field", sectionID: existingSection, fieldID });
      setComponentMenuOpen(false);
      return;
    }
    addSection("vertical", [fieldID]);
    setComponentMenuOpen(false);
  }

  function deleteSection(sectionID: string) {
    mutateDraft((prev) => ({
      ...prev,
      sections: (prev.sections ?? []).filter((sec) => sec.id !== sectionID),
    }));
    setSelection({ kind: "page" });
  }

  function moveSection(sectionID: string, delta: -1 | 1) {
    mutateDraft((prev) => {
      const list = [...(prev.sections ?? [])];
      const idx = list.findIndex((sec) => sec.id === sectionID);
      const nextIdx = idx + delta;
      if (idx < 0 || nextIdx < 0 || nextIdx >= list.length) return prev;
      const [moved] = list.splice(idx, 1);
      list.splice(nextIdx, 0, moved);
      return { ...prev, sections: list };
    });
  }

  function reorderSectionBefore(dragID: string, targetID: string) {
    if (dragID === targetID) return;
    mutateDraft((prev) => {
      const list = [...(prev.sections ?? [])];
      const from = list.findIndex((sec) => sec.id === dragID);
      const to = list.findIndex((sec) => sec.id === targetID);
      if (from < 0 || to < 0) return prev;
      const [moved] = list.splice(from, 1);
      list.splice(to, 0, moved);
      return { ...prev, sections: list };
    });
  }

  function moveFieldInSection(sectionID: string, fieldID: string, delta: -1 | 1) {
    updateSection(sectionID, (sec) => {
      const ids = [...(sec.fieldIDs ?? [])];
      const idx = ids.indexOf(fieldID);
      const nextIdx = idx + delta;
      if (idx < 0 || nextIdx < 0 || nextIdx >= ids.length) return sec;
      const [moved] = ids.splice(idx, 1);
      ids.splice(nextIdx, 0, moved);
      return { ...sec, fieldIDs: ids };
    });
  }

  function moveFieldToTarget(fromSectionID: string, fieldID: string, toSectionID: string, beforeFieldID?: string) {
    if (fromSectionID === toSectionID && fieldID === beforeFieldID) return;
    mutateDraft((prev) => ({
      ...prev,
      sections: (prev.sections ?? []).map((sec) => {
        const ids = (sec.fieldIDs ?? []).filter((fid) => fid !== fieldID);
        if (sec.id !== toSectionID) return { ...sec, fieldIDs: ids };
        if (beforeFieldID) {
          const targetIdx = ids.indexOf(beforeFieldID);
          if (targetIdx >= 0) {
            ids.splice(targetIdx, 0, fieldID);
            return { ...sec, fieldIDs: ids };
          }
        }
        ids.push(fieldID);
        return { ...sec, fieldIDs: ids };
      }),
    }));
    setSelection({ kind: "field", sectionID: toSectionID, fieldID });
  }

  function removeFieldFromSection(sectionID: string, fieldID: string) {
    updateSection(sectionID, (sec) => ({
      ...sec,
      fieldIDs: (sec.fieldIDs ?? []).filter((fid) => fid !== fieldID),
    }));
    setSelection({ kind: "section", sectionID });
  }

  function splitFieldToBodyBlock(sectionID: string, fieldID: string) {
    if (sections.length >= 20) return;
    const newID = nextUniqueSectionID(sections);
    mutateDraft((prev) => {
      const nextSections: RecordPageSection[] = [];
      for (const sec of prev.sections ?? []) {
        const filtered = (sec.fieldIDs ?? []).filter((fid) => fid !== fieldID);
        nextSections.push({ ...sec, fieldIDs: filtered });
        if (sec.id === sectionID) {
          nextSections.push({
            id: newID,
            title: "",
            showTitle: false,
            titleSize: "md",
            direction: "vertical",
            columns: 1,
            labelPosition: "top",
            showFieldName: true,
            showFieldIcon: true,
            tone: "none",
            bordered: true,
            fieldIDs: [fieldID],
          });
        }
      }
      return { ...prev, sections: nextSections };
    });
    setSelection({ kind: "section", sectionID: newID });
  }

  function applyPreset(preset: RecordPagePreset) {
    const generated = buildRecordPagePreset({ ...table, recordPage: draft }, preset);
    setResetToDefault(false);
    setDraft(generated);
    setSelection({ kind: "page" });
  }

  function handleResetDefault() {
    setResetToDefault(true);
    setDraft(buildRecordPagePreset({ ...table, recordPage: undefined }, "single_column"));
    setSelection({ kind: "page" });
  }

  const isDirty = resetToDefault
    ? initialState.hadSavedConfig
    : JSON.stringify(toRecordPageInput(draft)) !== initialState.snapshot;

  function requestClose() {
    if (saving) return;
    if (isDirty) {
      setConfirmDiscardOpen(true);
      return;
    }
    onClose();
  }

  function handleKeyDown(event: KeyboardEvent<HTMLDivElement>) {
    if (event.key === "Escape") {
      if (confirmDiscardOpen || event.defaultPrevented) return;
      event.stopPropagation();
      event.preventDefault();
      requestClose();
    }
  }

  const selectedSection =
    selection.kind === "section" || selection.kind === "field"
      ? sections.find((sec) => sec.id === selection.sectionID)
      : undefined;
  const selectedField =
    selection.kind === "field" ? fieldByID.get(selection.fieldID) : undefined;
  const inspectorTitle =
    selection.kind === "section" && selectedSection
      ? normalizeSection(selectedSection).direction === "horizontal"
        ? wt("RecordPageHorizontalLayout")
        : wt("RecordPageVerticalLayout")
      : selection.kind === "field" && selectedSection && selectedField
        ? wt("RecordPageFieldSettings")
        : wt("RecordPageSettings");

  const presetOptions: Array<{ value: RecordPagePreset; label: string }> = [
    { value: "single_column", label: wt("RecordPagePresetSingleColumn") },
    { value: "two_column", label: wt("RecordPagePresetTwoColumn") },
    { value: "doc_first", label: wt("RecordPagePresetDocFirst") },
    { value: "grouped", label: wt("RecordPagePresetGrouped") },
  ];

  const modeOptions: Array<{ value: RecordPageMode; label: string; icon: typeof PanelRight }> = [
    { value: "side_peek", label: wt("RecordPageModeSidePeek"), icon: PanelRight },
    { value: "full_page", label: wt("RecordPageModeFullPage"), icon: Maximize2 },
  ];

  const toneOptions: Array<{ value: RecordPageTone; label: string; swatch: string }> = [
    { value: "none", label: wt("RecordPageToneNone"), swatch: "bg-background border-border" },
    { value: "muted", label: wt("RecordPageToneMuted"), swatch: "bg-muted border-border" },
    { value: "blue", label: wt("RecordPageToneBlue"), swatch: "bg-option-6-bg border-option-6-fg/30" },
    { value: "warm", label: wt("RecordPageToneWarm"), swatch: "bg-warning-soft border-warning/35" },
  ];

  const handleDragOver = (event: DragEvent) => {
    event.preventDefault();
  };

  return (
    <div
      ref={rootRef}
      tabIndex={-1}
      role="dialog"
      aria-label={wt("CustomizeRecordPageTitle")}
      data-record-page-designer=""
      onKeyDown={handleKeyDown}
      className="@container/designer absolute inset-0 z-50 flex flex-col overflow-hidden bg-background text-foreground outline-none"
    >
      <header className="flex h-12 shrink-0 items-center justify-between gap-2 border-b border-border bg-background px-3">
        <div className="flex min-w-0 flex-1 items-center gap-2">
          <h2 className="truncate text-sm font-semibold">{wt("CustomizeRecordPageTitle")}</h2>
          {saveError && (
            <span role="alert" className="truncate text-xs text-destructive">
              {saveError}
            </span>
          )}
        </div>
        <div className="flex shrink-0 items-center gap-1">
          <Button
            type="button"
            size="sm"
            variant={selection.kind === "page" ? "secondary" : "ghost"}
            aria-label={wt("RecordPageSettings")}
            title={wt("RecordPageSettings")}
            className="h-8 shrink-0 gap-1.5 px-2 text-xs @min-[541px]/designer:px-2.5"
            onClick={() => {
              setSelection({ kind: "page" });
              setNarrowInspectorOpen((prev) => (selection.kind === "page" ? !prev : true));
            }}
          >
            <Settings2 className="size-3.5 shrink-0" aria-hidden />
            <span className="@max-[541px]/designer:hidden">{wt("RecordPageSettings")}</span>
          </Button>

          <DropdownMenu>
            <DropdownMenuTrigger asChild>
              <Button
                type="button"
                size="icon-sm"
                variant="ghost"
                className="shrink-0"
                aria-label={wt("MoreActions")}
                title={wt("MoreActions")}
              >
                <MoreHorizontal className="size-4" />
              </Button>
            </DropdownMenuTrigger>
            <DropdownMenuContent align="end" className="w-52 p-1">
              <DropdownMenuLabel>{wt("RecordPageApplyPreset")}</DropdownMenuLabel>
              {presetOptions.map((preset) => (
                <DropdownMenuItem key={preset.value} onSelect={() => applyPreset(preset.value)}>
                  {preset.label}
                </DropdownMenuItem>
              ))}
              <DropdownMenuSeparator />
              <DropdownMenuItem onSelect={handleResetDefault}>
                {wt("RecordPageResetDefault")}
              </DropdownMenuItem>
            </DropdownMenuContent>
          </DropdownMenu>

          <Button type="button" size="sm" variant="ghost" className="h-8 shrink-0 px-2.5 text-xs @min-[541px]/designer:px-3" disabled={saving} onClick={requestClose}>
            {wt("Cancel")}
          </Button>
          <Button
            type="button"
            size="sm"
            className="h-8 shrink-0 gap-1 px-2.5 text-xs @min-[541px]/designer:px-3"
            disabled={saving}
            onClick={() => {
              setSaveError(undefined);
              onSave(
                resetToDefault ? null : toRecordPageInput(draft),
                onClose,
                (message) => setSaveError(message),
              );
            }}
          >
            <Check className="size-3.5 shrink-0" aria-hidden />
            <span>{wt("RecordPageComplete")}</span>
          </Button>
        </div>
      </header>

      <div className="relative flex min-h-0 flex-1 overflow-hidden">
        <div className="relative min-w-0 flex-1 overflow-hidden">
          <div
            data-designer-canvas=""
            onClick={() => {
              setSelection({ kind: "page" });
              setNarrowInspectorOpen(false);
            }}
            className="h-full overflow-y-auto bg-muted/35 p-4 @min-[720px]/designer:p-8"
          >
            <div className="mx-auto max-w-(--doc-width) space-y-4 pb-24">
              <div
                onClick={(event) => {
                  event.stopPropagation();
                  setSelection({ kind: "page" });
                  setNarrowInspectorOpen(true);
                }}
              className={`cursor-pointer rounded-lg px-2 py-1.5 transition-colors ${
                selection.kind === "page" ? "ring-1 ring-primary/40 bg-background/60" : "hover:bg-background/40"
              }`}
            >
              <div
                className={
                  draft.titleSize === "large"
                    ? "text-[26px] leading-tight font-bold tracking-tight"
                    : "text-xl leading-tight font-bold"
                }
              >
                {titlePreviewText}
              </div>
            </div>

            {sections.map((rawSection, secIndex) => {
              const sec = normalizeSection(rawSection);
              const isSectionSelected =
                (selection.kind === "section" || selection.kind === "field") &&
                selection.sectionID === sec.id;
              const toneClass = sectionToneClass(sec.tone, sec.bordered);
              const secFields = sec.fieldIDs
                .map((fid) => fieldByID.get(fid))
                .filter((field): field is FieldInfo => Boolean(field));

              return (
                <div
                  key={sec.id}
                  data-designer-section={sec.id}
                  draggable
                  onDragStart={(event) => {
                    event.stopPropagation();
                    dragRef.current = { kind: "section", sectionID: sec.id };
                  }}
                  onDragOver={handleDragOver}
                  onDrop={(event) => {
                    event.preventDefault();
                    event.stopPropagation();
                    const payload = dragRef.current;
                    dragRef.current = null;
                    if (!payload) return;
                    if (payload.kind === "section") {
                      reorderSectionBefore(payload.sectionID, sec.id);
                    } else if (payload.kind === "field") {
                      moveFieldToTarget(payload.fromSectionID, payload.fieldID, sec.id);
                    }
                  }}
                  onClick={(event) => {
                    event.stopPropagation();
                    setSelection({ kind: "section", sectionID: sec.id });
                    setNarrowInspectorOpen(true);
                  }}
                  className={`relative rounded-xl p-4 transition-all ${toneClass} ${
                    isSectionSelected
                      ? "border-2 border-primary shadow-sm"
                      : sec.bordered
                        ? "border border-border hover:border-primary/40"
                        : "border border-dashed border-border/70 hover:border-primary/40"
                  }`}
                >
                  {isSectionSelected && (
                    <div
                      onClick={(event) => event.stopPropagation()}
                      className="absolute -top-4 left-1/2 z-10 flex -translate-x-1/2 items-center gap-0.5 rounded-full border border-border bg-background px-2 py-0.5 shadow-md"
                    >
                      <span className="inline-flex cursor-grab items-center px-1 text-muted-foreground">
                        <GripVertical className="size-3.5" aria-hidden />
                      </span>
                      <Button
                        type="button"
                        size="icon-sm"
                        variant="ghost"
                        className="size-6"
                        aria-label={wt("Up")}
                        title={wt("Up")}
                        disabled={secIndex === 0}
                        onClick={() => moveSection(sec.id, -1)}
                      >
                        <ArrowUp className="size-3" />
                      </Button>
                      <Button
                        type="button"
                        size="icon-sm"
                        variant="ghost"
                        className="size-6"
                        aria-label={wt("Down")}
                        title={wt("Down")}
                        disabled={secIndex === sections.length - 1}
                        onClick={() => moveSection(sec.id, 1)}
                      >
                        <ArrowDown className="size-3" />
                      </Button>

                      <Popover
                        open={sectionAddFieldID === sec.id}
                        onOpenChange={(open) => {
                          setSectionAddFieldID(open ? sec.id : undefined);
                          if (!open) setSectionFieldSearch("");
                        }}
                      >
                        <PopoverTrigger asChild>
                          <Button type="button" size="sm" variant="ghost" className="h-6 gap-1 px-2 text-xs">
                            <Plus className="size-3" aria-hidden />
                            <span>{wt("RecordPageAddFieldToSection")}</span>
                          </Button>
                        </PopoverTrigger>
                        <PopoverContent align="center" sideOffset={6} className="w-60 p-2">
                          <div className="relative mb-2">
                            <Search className="pointer-events-none absolute left-2 top-1/2 size-3.5 -translate-y-1/2 text-muted-foreground" />
                            <Input
                              aria-label={wt("SearchFields")}
                              placeholder={wt("SearchFields")}
                              value={sectionFieldSearch}
                              onChange={(event) => setSectionFieldSearch(event.target.value)}
                              className="h-7 pl-7 text-xs"
                            />
                          </div>
                          <div className="max-h-56 overflow-y-auto space-y-0.5">
                            {filteredSectionFields.map((field) => {
                              const alreadyHere = sec.fieldIDs.includes(field.id);
                              const placedElsewhere = placedFieldToSection.has(field.id) && !alreadyHere;
                              return (
                                <button
                                  key={field.id}
                                  type="button"
                                  disabled={alreadyHere}
                                  onClick={() => {
                                    if (alreadyHere) return;
                                    addFieldToSection(sec.id, field.id);
                                    setSectionAddFieldID(undefined);
                                    setSectionFieldSearch("");
                                  }}
                                  className={`flex w-full items-center gap-2 rounded-control px-2 py-1.5 text-left text-xs ${
                                    alreadyHere ? "cursor-default text-muted-foreground opacity-60" : "hover:bg-hover"
                                  }`}
                                >
                                  <FieldIcon kind={field.kind} className="size-3.5 shrink-0 text-muted-foreground" />
                                  <span className="min-w-0 flex-1 truncate">{field.name}</span>
                                  {alreadyHere ? (
                                    <span className="inline-flex shrink-0 items-center gap-1 text-[10px] text-muted-foreground">
                                      <Check className="size-3" aria-hidden />
                                      {wt("RecordPageInThisSection")}
                                    </span>
                                  ) : placedElsewhere ? (
                                    <span className="shrink-0 rounded-sm bg-primary-soft px-1.5 py-0.5 text-[10px] font-medium text-primary">
                                      {wt("RecordPageMoveHere")}
                                    </span>
                                  ) : null}
                                </button>
                              );
                            })}
                          </div>
                        </PopoverContent>
                      </Popover>

                      <Button
                        type="button"
                        size="icon-sm"
                        variant="ghost"
                        className="size-6 text-muted-foreground hover:text-destructive"
                        aria-label={wt("RecordPageDeleteSection")}
                        title={wt("RecordPageDeleteSection")}
                        onClick={() => deleteSection(sec.id)}
                      >
                        <Trash2 className="size-3.5" />
                      </Button>
                    </div>
                  )}

                  {sec.showTitle && sec.title && (
                    <div className={`mb-3 text-foreground ${sectionTitleSizeClass(sec.titleSize)}`}>
                      {sec.title}
                    </div>
                  )}

                  {secFields.length === 0 ? (
                    <div className="rounded-lg border border-dashed border-border/80 py-6 text-center text-xs text-muted-foreground">
                      {wt("RecordPageEmptySection")}
                    </div>
                  ) : sec.direction === "horizontal" ? (
                    <div
                      className={
                        sec.align === "stretch"
                          ? "grid grid-cols-[repeat(auto-fit,minmax(140px,1fr))] gap-3"
                          : "flex flex-wrap items-start gap-x-5 gap-y-2.5"
                      }
                    >
                      {secFields.map((field) => {
                        const isFieldSelected =
                          selection.kind === "field" &&
                          selection.sectionID === sec.id &&
                          selection.fieldID === field.id;
                        return (
                          <div
                            key={field.id}
                            data-designer-field={field.id}
                            draggable
                            onDragStart={(event) => {
                              event.stopPropagation();
                              dragRef.current = { kind: "field", fromSectionID: sec.id, fieldID: field.id };
                            }}
                            onDragOver={handleDragOver}
                            onDrop={(event) => {
                              event.preventDefault();
                              event.stopPropagation();
                              const payload = dragRef.current;
                              dragRef.current = null;
                              if (payload?.kind === "field") {
                                moveFieldToTarget(payload.fromSectionID, payload.fieldID, sec.id, field.id);
                              }
                            }}
                            onClick={(event) => {
                              event.stopPropagation();
                              setSelection({ kind: "field", sectionID: sec.id, fieldID: field.id });
                              setNarrowInspectorOpen(true);
                            }}
                            className={`min-w-0 cursor-pointer rounded-md px-2 py-1 transition-colors ${
                              isFieldSelected
                                ? "ring-2 ring-primary bg-background/80"
                                : "hover:bg-background/60"
                            } ${
                              sec.labelPosition === "top"
                                ? "flex flex-col gap-1"
                                : "inline-flex items-center gap-2"
                            }`}
                          >
                            {(sec.showFieldName || sec.showFieldIcon) && (
                              <span className="inline-flex shrink-0 items-center gap-1 text-xs text-muted-foreground">
                                {sec.showFieldIcon && <FieldIcon kind={field.kind} className="size-3.5 shrink-0" />}
                                {sec.showFieldName && <span>{field.name}</span>}
                              </span>
                            )}
                            <LiveFieldPreview field={field} row={row} refs={refs} locale={locale} />
                          </div>
                        );
                      })}
                    </div>
                  ) : (
                    <div
                      className={
                        sec.columns === 2
                          ? "grid grid-cols-1 gap-x-6 gap-y-2.5 sm:grid-cols-2"
                          : "grid grid-cols-1 gap-y-2.5"
                      }
                    >
                      {secFields.map((field) => {
                        const isFieldSelected =
                          selection.kind === "field" &&
                          selection.sectionID === sec.id &&
                          selection.fieldID === field.id;
                        return (
                          <div
                            key={field.id}
                            data-designer-field={field.id}
                            draggable
                            onDragStart={(event) => {
                              event.stopPropagation();
                              dragRef.current = { kind: "field", fromSectionID: sec.id, fieldID: field.id };
                            }}
                            onDragOver={handleDragOver}
                            onDrop={(event) => {
                              event.preventDefault();
                              event.stopPropagation();
                              const payload = dragRef.current;
                              dragRef.current = null;
                              if (payload?.kind === "field") {
                                moveFieldToTarget(payload.fromSectionID, payload.fieldID, sec.id, field.id);
                              }
                            }}
                            onClick={(event) => {
                              event.stopPropagation();
                              setSelection({ kind: "field", sectionID: sec.id, fieldID: field.id });
                              setNarrowInspectorOpen(true);
                            }}
                            className={`min-w-0 cursor-pointer rounded-md px-2 py-1.5 transition-colors ${
                              isFieldSelected
                                ? "ring-2 ring-primary bg-background/80"
                                : "hover:bg-background/60"
                            } ${
                              sec.labelPosition === "top"
                                ? "grid gap-1"
                                : "grid grid-cols-[min(140px,40%)_minmax(0,1fr)] items-start gap-2"
                            }`}
                          >
                            {(sec.showFieldName || sec.showFieldIcon) && (
                              <div className="flex min-h-6 items-center gap-1.5 text-xs font-medium text-muted-foreground">
                                {sec.showFieldIcon && <FieldIcon kind={field.kind} className="size-3.5 shrink-0" />}
                                {sec.showFieldName && <span className="truncate">{field.name}</span>}
                              </div>
                            )}
                            <LiveFieldPreview field={field} row={row} refs={refs} locale={locale} />
                          </div>
                        );
                      })}
                    </div>
                  )}
                </div>
              );
            })}
            </div>
          </div>

          <div
            onClick={(event) => event.stopPropagation()}
            className="absolute bottom-5 left-5 z-10"
          >
            <Popover
              open={componentMenuOpen}
              onOpenChange={(open) => {
                setComponentMenuOpen(open);
                if (!open) setComponentSearch("");
              }}
            >
              <PopoverTrigger asChild>
                <Button type="button" size="sm" className="h-9 gap-1.5 rounded-full px-4 shadow-lg">
                  <Plus className="size-4" aria-hidden />
                  <span>{wt("RecordPageAddComponent")}</span>
                </Button>
              </PopoverTrigger>
              <PopoverContent side="top" align="start" sideOffset={8} className="w-64 p-2">
                <div className="relative mb-2">
                  <Search className="pointer-events-none absolute left-2 top-1/2 size-3.5 -translate-y-1/2 text-muted-foreground" />
                  <Input
                    aria-label={wt("SearchFields")}
                    placeholder={wt("SearchFields")}
                    value={componentSearch}
                    onChange={(event) => setComponentSearch(event.target.value)}
                    className="h-7 pl-7 text-xs"
                  />
                </div>
                <div className="max-h-52 overflow-y-auto space-y-0.5">
                  {filteredComponents.map((field) => {
                    const existingSection = placedFieldToSection.get(field.id);
                    const targetSectionID =
                      selection.kind === "section" || selection.kind === "field" ? selection.sectionID : undefined;
                    const alreadyHere = !!targetSectionID && existingSection === targetSectionID;
                    const moveIntoSelected = !!targetSectionID && !!existingSection && existingSection !== targetSectionID;
                    const placedElsewhere = !targetSectionID && !!existingSection;
                    const blockedByLimit = !targetSectionID && !existingSection && sections.length >= 20;
                    const itemDisabled = alreadyHere || blockedByLimit;
                    return (
                      <button
                        key={field.id}
                        type="button"
                        disabled={itemDisabled}
                        title={blockedByLimit ? wt("RecordPageSectionLimit") : undefined}
                        onClick={() => addFieldFromComponentMenu(field.id)}
                        className={`flex w-full items-center gap-2 rounded-control px-2 py-1.5 text-left text-xs ${
                          itemDisabled ? "cursor-default text-muted-foreground opacity-60" : "hover:bg-hover"
                        }`}
                      >
                        <FieldIcon kind={field.kind} className="size-3.5 shrink-0 text-muted-foreground" />
                        <span className="min-w-0 flex-1 truncate">{field.name}</span>
                        {alreadyHere ? (
                          <span className="inline-flex shrink-0 items-center gap-1 text-[10px] text-muted-foreground">
                            <Check className="size-3" aria-hidden />
                            {wt("RecordPageInThisSection")}
                          </span>
                        ) : moveIntoSelected ? (
                          <span className="shrink-0 rounded-sm bg-primary-soft px-1.5 py-0.5 text-[10px] font-medium text-primary">
                            {wt("RecordPageMoveHere")}
                          </span>
                        ) : blockedByLimit ? (
                          <span className="shrink-0 text-[10px] text-muted-foreground">
                            {wt("RecordPageSectionLimit")}
                          </span>
                        ) : placedElsewhere ? (
                          <span className="shrink-0 text-[10px] text-muted-foreground">
                            {wt("RecordPageAlreadyAdded")}
                          </span>
                        ) : null}
                      </button>
                    );
                  })}
                </div>
                <div className="my-2 border-t border-border" />
                {sections.length >= 20 && (
                  <p className="mb-1.5 px-2 text-[11px] text-muted-foreground">
                    {wt("RecordPageSectionLimit")}
                  </p>
                )}
                <div className="grid gap-0.5">
                  <button
                    type="button"
                    disabled={sections.length >= 20}
                    title={sections.length >= 20 ? wt("RecordPageSectionLimit") : undefined}
                    onClick={() => {
                      addSection("horizontal");
                      setComponentMenuOpen(false);
                    }}
                    className="flex w-full items-center gap-2 rounded-control px-2 py-1.5 text-left text-xs font-medium hover:bg-hover disabled:opacity-50"
                  >
                    <Columns2 className="size-3.5 text-primary" aria-hidden />
                    <span>{wt("RecordPageHorizontalLayout")}</span>
                  </button>
                  <button
                    type="button"
                    disabled={sections.length >= 20}
                    title={sections.length >= 20 ? wt("RecordPageSectionLimit") : undefined}
                    onClick={() => {
                      addSection("vertical");
                      setComponentMenuOpen(false);
                    }}
                    className="flex w-full items-center gap-2 rounded-control px-2 py-1.5 text-left text-xs font-medium hover:bg-hover disabled:opacity-50"
                  >
                    <Rows2 className="size-3.5 text-primary" aria-hidden />
                    <span>{wt("RecordPageVerticalLayout")}</span>
                  </button>
                  <button
                    type="button"
                    disabled={sections.length >= 20}
                    title={sections.length >= 20 ? wt("RecordPageSectionLimit") : undefined}
                    onClick={() => {
                      addSection("body");
                      setComponentMenuOpen(false);
                    }}
                    className="flex w-full items-center gap-2 rounded-control px-2 py-1.5 text-left text-xs font-medium hover:bg-hover disabled:opacity-50"
                  >
                    <FileText className="size-3.5 text-primary" aria-hidden />
                    <span>{wt("RecordPageFullWidthBody")}</span>
                  </button>
                </div>
              </PopoverContent>
            </Popover>
          </div>
        </div>

        <aside
          data-designer-inspector=""
          data-narrow-open={narrowInspectorOpen ? "true" : "false"}
          aria-label={wt("RecordPageSettings")}
          className={`shrink-0 overflow-y-auto border-l border-border bg-background p-4 @max-[720px]/designer:absolute @max-[720px]/designer:inset-y-0 @max-[720px]/designer:right-0 @max-[720px]/designer:z-20 @max-[720px]/designer:w-[min(280px,92%)] @max-[720px]/designer:shadow-xl ${
            narrowInspectorOpen ? "" : "@max-[720px]/designer:hidden"
          } @min-[720px]/designer:static @min-[720px]/designer:z-auto @min-[720px]/designer:w-[268px] @min-[720px]/designer:shadow-none @min-[920px]/designer:w-[300px]`}
        >
          <div className="mb-4 flex items-center justify-between gap-2">
            <h3 className="min-w-0 truncate text-sm font-semibold">{inspectorTitle}</h3>
            <Button
              type="button"
              size="icon-sm"
              variant="ghost"
              aria-label={wt("Close")}
              title={wt("Close")}
              className="size-7 shrink-0 @min-[720px]/designer:hidden"
              onClick={() => setNarrowInspectorOpen(false)}
            >
              <X className="size-4" aria-hidden />
            </Button>
          </div>
          {selection.kind === "page" && (
            <div className="grid gap-4">

              <div className="grid gap-1.5 text-xs font-medium text-muted-foreground">
                <span>{wt("RecordPageTitleField")}</span>
                <TableSelect
                  aria-label={wt("RecordPageTitleField")}
                  value={draft.titleFieldID ?? ""}
                  searchable
                  options={[
                    {
                      value: "",
                      label: table.fields.find((f) => f.id === table.primary)?.name ?? wt("Primary"),
                    },
                    ...table.fields
                      .filter((f) => f.id !== table.primary)
                      .map((field) => ({
                        value: field.id,
                        label: field.name,
                        icon: <FieldIcon kind={field.kind} className="size-3.5" />,
                      })),
                  ]}
                  onChange={(nextValue) => {
                    const nextID = nextValue || undefined;
                    mutateDraft((prev) => ({ ...prev, titleFieldID: nextID }));
                  }}
                />
              </div>

              <div className="grid gap-1.5">
                <span className="text-xs font-medium text-muted-foreground">{wt("RecordPageTitleSize")}</span>
                <div className="grid grid-cols-2 gap-1 rounded-control bg-muted/50 p-0.5">
                  {(
                    [
                      ["default", wt("RecordPageTitleSizeDefault")],
                      ["large", wt("RecordPageTitleSizeLarge")],
                    ] as Array<[RecordPageTitleSize, string]>
                  ).map(([value, label]) => (
                    <button
                      key={value}
                      type="button"
                      aria-pressed={(draft.titleSize ?? "default") === value}
                      onClick={() => mutateDraft((prev) => ({ ...prev, titleSize: value }))}
                      className={`h-7 rounded-sm text-xs font-medium transition-colors ${
                        (draft.titleSize ?? "default") === value
                          ? "bg-background text-primary shadow-2xs"
                          : "text-muted-foreground hover:text-foreground"
                      }`}
                    >
                      {label}
                    </button>
                  ))}
                </div>
              </div>

              <div className="grid gap-1.5">
                <span className="text-xs font-medium text-muted-foreground">{wt("RecordPageMode")}</span>
                <div className="grid grid-cols-2 gap-1 rounded-control bg-muted/50 p-0.5">
                  {modeOptions.map((opt) => {
                    const Icon = opt.icon;
                    const active = effectiveRecordPageMode(draft) === opt.value;
                    return (
                      <button
                        key={opt.value}
                        type="button"
                        aria-pressed={active}
                        onClick={() => mutateDraft((prev) => ({ ...prev, mode: opt.value }))}
                        className={`inline-flex h-7 items-center justify-center gap-1 rounded-sm px-1 text-[11px] font-medium transition-colors ${
                          active
                            ? "bg-background text-primary shadow-2xs"
                            : "text-muted-foreground hover:text-foreground"
                        }`}
                      >
                        <Icon className="size-3 shrink-0" aria-hidden />
                        <span className="truncate">{opt.label}</span>
                      </button>
                    );
                  })}
                </div>
              </div>

              <div className="grid gap-1.5">
                <span className="text-xs font-medium text-muted-foreground">{wt("RecordPagePresets")}</span>
                <div className="grid grid-cols-2 gap-1.5">
                  {presetOptions.map((preset) => (
                    <Button
                      key={preset.value}
                      type="button"
                      size="sm"
                      variant={draft.preset === preset.value ? "secondary" : "outline"}
                      className="h-8 justify-start px-2.5 text-xs"
                      onClick={() => applyPreset(preset.value)}
                    >
                      {preset.label}
                    </Button>
                  ))}
                </div>
              </div>

              <div className="grid gap-2.5 border-t border-border pt-3 text-xs">
                <label className="flex items-center justify-between gap-2">
                  <span>{wt("RecordPageFollowViewHidden")}</span>
                  <Switch
                    aria-label={wt("RecordPageFollowViewHidden")}
                    checked={!!draft.followViewHidden}
                    onCheckedChange={(checked) =>
                      mutateDraft((prev) => ({ ...prev, followViewHidden: checked === true }))
                    }
                  />
                </label>
                <label className="flex items-center justify-between gap-2">
                  <span>{wt("RecordPageShowBacklinks")}</span>
                  <Switch
                    aria-label={wt("RecordPageShowBacklinks")}
                    checked={draft.showBacklinks !== false}
                    onCheckedChange={(checked) =>
                      mutateDraft((prev) => ({ ...prev, showBacklinks: checked === true }))
                    }
                  />
                </label>
                <label className="flex items-center justify-between gap-2">
                  <span>{wt("RecordPageShowPlugins")}</span>
                  <Switch
                    aria-label={wt("RecordPageShowPlugins")}
                    checked={draft.showPlugins !== false}
                    onCheckedChange={(checked) =>
                      mutateDraft((prev) => ({ ...prev, showPlugins: checked === true }))
                    }
                  />
                </label>
              </div>
            </div>
          )}

          {selection.kind === "section" && selectedSection && (() => {
            const norm = normalizeSection(selectedSection);
            return (
              <div className="grid gap-4">

                <div className="grid gap-2.5 border-b border-border pb-4">
                  <span className="text-xs font-semibold text-foreground">{wt("RecordPageSectionHeader")}</span>
                  <label className="grid gap-1 text-xs text-muted-foreground">
                    {wt("RecordPageSectionTitle")}
                    <Input
                      aria-label={wt("RecordPageSectionTitle")}
                      placeholder={wt("RecordPageSectionTitlePlaceholder")}
                      value={selectedSection.title}
                      onChange={(event) => {
                        const val = event.target.value;
                        updateSection(norm.id, (sec) => ({
                          ...sec,
                          title: val,
                          ...(val.trim() === "" ? { collapsed: false } : {}),
                        }));
                      }}
                      className="h-8 text-xs"
                    />
                  </label>
                  <label className="flex items-center justify-between gap-2 text-xs">
                    <span>{wt("RecordPageShowTitle")}</span>
                    <Switch
                      aria-label={wt("RecordPageShowTitle")}
                      checked={norm.showTitle}
                      onCheckedChange={(checked) =>
                        updateSection(norm.id, (sec) => ({
                          ...sec,
                          showTitle: checked === true,
                          ...(checked !== true ? { collapsed: false } : {}),
                        }))
                      }
                    />
                  </label>
                  <div className="grid grid-cols-3 gap-1 rounded-control bg-muted/50 p-0.5">
                    {(
                      [
                        ["sm", wt("RecordPageSizeSm")],
                        ["md", wt("RecordPageSizeMd")],
                        ["lg", wt("RecordPageSizeLg")],
                      ] as Array<[RecordPageSectionTitleSize, string]>
                    ).map(([size, label]) => (
                      <button
                        key={size}
                        type="button"
                        aria-pressed={norm.titleSize === size}
                        onClick={() => updateSection(norm.id, (sec) => ({ ...sec, titleSize: size }))}
                        className={`h-7 rounded-sm text-xs font-medium transition-colors ${
                          norm.titleSize === size
                            ? "bg-background text-primary shadow-2xs"
                            : "text-muted-foreground hover:text-foreground"
                        }`}
                      >
                        {label}
                      </button>
                    ))}
                  </div>
                </div>

                <div className="grid gap-3 border-b border-border pb-4">
                  <span className="text-xs font-semibold text-foreground">{wt("RecordPageSectionContent")}</span>

                  <div className="grid gap-1.5">
                    <span className="text-xs text-muted-foreground">{wt("RecordPageLayoutArrangement")}</span>
                    <div className="grid grid-cols-2 gap-1 rounded-control bg-muted/50 p-0.5">
                      {(
                        [
                          ["vertical", wt("RecordPageVerticalLayout")],
                          ["horizontal", wt("RecordPageHorizontalLayout")],
                        ] as Array<[RecordPageDirection, string]>
                      ).map(([dir, label]) => (
                        <button
                          key={dir}
                          type="button"
                          aria-pressed={norm.direction === dir}
                          onClick={() =>
                            updateSection(norm.id, (sec) => ({
                              ...sec,
                              direction: dir,
                              ...(dir === "horizontal" ? { columns: 1, align: sec.align ?? "left" } : {}),
                            }))
                          }
                          className={`h-7 rounded-sm text-xs font-medium transition-colors ${
                            norm.direction === dir
                              ? "bg-background text-primary shadow-2xs"
                              : "text-muted-foreground hover:text-foreground"
                          }`}
                        >
                          {label}
                        </button>
                      ))}
                    </div>

                    {norm.direction === "horizontal" ? (
                      <div className="grid grid-cols-2 gap-1 rounded-control bg-muted/50 p-0.5">
                        {(
                          [
                            ["left", wt("RecordPageAlignLeft")],
                            ["stretch", wt("RecordPageAlignStretch")],
                          ] as Array<[RecordPageAlign, string]>
                        ).map(([align, label]) => (
                          <button
                            key={align}
                            type="button"
                            aria-pressed={norm.align === align}
                            onClick={() => updateSection(norm.id, (sec) => ({ ...sec, align }))}
                            className={`h-7 rounded-sm text-xs font-medium transition-colors ${
                              norm.align === align
                                ? "bg-background text-primary shadow-2xs"
                                : "text-muted-foreground hover:text-foreground"
                            }`}
                          >
                            {label}
                          </button>
                        ))}
                      </div>
                    ) : (
                      <div className="grid grid-cols-2 gap-1 rounded-control bg-muted/50 p-0.5">
                        {(
                          [
                            [1, wt("RecordPageColumnsOne")],
                            [2, wt("RecordPageColumnsTwo")],
                          ] as Array<[1 | 2, string]>
                        ).map(([cols, label]) => (
                          <button
                            key={cols}
                            type="button"
                            aria-pressed={norm.columns === cols}
                            onClick={() => updateSection(norm.id, (sec) => ({ ...sec, columns: cols }))}
                            className={`h-7 rounded-sm text-xs font-medium transition-colors ${
                              norm.columns === cols
                                ? "bg-background text-primary shadow-2xs"
                                : "text-muted-foreground hover:text-foreground"
                            }`}
                          >
                            {label}
                          </button>
                        ))}
                      </div>
                    )}
                  </div>

                  <label className="flex items-center justify-between gap-2 text-xs">
                    <span>{wt("RecordPageShowFieldName")}</span>
                    <Switch
                      aria-label={wt("RecordPageShowFieldName")}
                      checked={norm.showFieldName}
                      onCheckedChange={(checked) =>
                        updateSection(norm.id, (sec) => ({ ...sec, showFieldName: checked === true }))
                      }
                    />
                  </label>

                  <label className="flex items-center justify-between gap-2 text-xs">
                    <span>{wt("RecordPageShowFieldIcon")}</span>
                    <Switch
                      aria-label={wt("RecordPageShowFieldIcon")}
                      checked={norm.showFieldIcon}
                      onCheckedChange={(checked) =>
                        updateSection(norm.id, (sec) => ({ ...sec, showFieldIcon: checked === true }))
                      }
                    />
                  </label>

                  <div className="grid gap-1.5">
                    <span className="text-xs text-muted-foreground">{wt("RecordPageLabelPosition")}</span>
                    <div className="grid grid-cols-2 gap-1 rounded-control bg-muted/50 p-0.5">
                      {(
                        [
                          ["side", wt("RecordPageLabelSide")],
                          ["top", wt("RecordPageLabelTop")],
                        ] as Array<[RecordPageLabelPosition, string]>
                      ).map(([pos, label]) => (
                        <button
                          key={pos}
                          type="button"
                          aria-pressed={norm.labelPosition === pos}
                          onClick={() => updateSection(norm.id, (sec) => ({ ...sec, labelPosition: pos }))}
                          className={`h-7 rounded-sm text-xs font-medium transition-colors ${
                            norm.labelPosition === pos
                              ? "bg-background text-primary shadow-2xs"
                              : "text-muted-foreground hover:text-foreground"
                          }`}
                        >
                          {label}
                        </button>
                      ))}
                    </div>
                  </div>
                </div>

                <div className="grid gap-3">
                  <span className="text-xs font-semibold text-foreground">{wt("RecordPageSectionAppearance")}</span>
                  <div className="grid gap-1.5">
                    <span className="text-xs text-muted-foreground">{wt("RecordPageTone")}</span>
                    <div className="grid grid-cols-4 gap-1.5">
                      {toneOptions.map((tone) => (
                        <button
                          key={tone.value}
                          type="button"
                          aria-pressed={norm.tone === tone.value}
                          onClick={() => updateSection(norm.id, (sec) => ({ ...sec, tone: tone.value }))}
                          className={`flex flex-col items-center gap-1 rounded-control border p-1.5 text-[11px] transition-colors ${
                            norm.tone === tone.value
                              ? "border-primary bg-primary/5 text-primary"
                              : "border-border text-muted-foreground hover:text-foreground"
                          }`}
                        >
                          <span className={`size-4 rounded-sm border ${tone.swatch}`} />
                          <span>{tone.label}</span>
                        </button>
                      ))}
                    </div>
                  </div>
                  <label className="flex items-center justify-between gap-2 text-xs">
                    <span>{wt("RecordPageBordered")}</span>
                    <Switch
                      aria-label={wt("RecordPageBordered")}
                      checked={norm.bordered}
                      onCheckedChange={(checked) =>
                        updateSection(norm.id, (sec) => ({ ...sec, bordered: checked === true }))
                      }
                    />
                  </label>
                </div>
              </div>
            );
          })()}

          {selection.kind === "field" && selectedSection && selectedField && (() => {
            const ids = selectedSection.fieldIDs ?? [];
            const fieldIdx = ids.indexOf(selectedField.id);
            return (
              <div className="grid gap-4">
                <div className="flex items-center gap-2 rounded-lg border bg-muted/30 px-3 py-2">
                  <FieldIcon kind={selectedField.kind} className="size-4 shrink-0 text-muted-foreground" />
                  <span className="min-w-0 flex-1 truncate text-sm font-medium">{selectedField.name}</span>
                </div>
                <div className="grid grid-cols-2 gap-2">
                  <Button
                    type="button"
                    size="sm"
                    variant="outline"
                    disabled={fieldIdx <= 0}
                    onClick={() => moveFieldInSection(selectedSection.id, selectedField.id, -1)}
                  >
                    <ArrowUp className="size-3.5" />
                    {wt("Up")}
                  </Button>
                  <Button
                    type="button"
                    size="sm"
                    variant="outline"
                    disabled={fieldIdx < 0 || fieldIdx >= ids.length - 1}
                    onClick={() => moveFieldInSection(selectedSection.id, selectedField.id, 1)}
                  >
                    <ArrowDown className="size-3.5" />
                    {wt("Down")}
                  </Button>
                </div>
                {selectedField.kind === "text" && (
                  <Button
                    type="button"
                    size="sm"
                    variant="secondary"
                    disabled={sections.length >= 20}
                    onClick={() => splitFieldToBodyBlock(selectedSection.id, selectedField.id)}
                  >
                    <FileText className="size-3.5" />
                    {wt("RecordPageSplitToBody")}
                  </Button>
                )}
                <Button
                  type="button"
                  size="sm"
                  variant="outline"
                  className="text-destructive hover:text-destructive"
                  onClick={() => removeFieldFromSection(selectedSection.id, selectedField.id)}
                >
                  <Trash2 className="size-3.5" />
                  {wt("RecordPageRemoveField")}
                </Button>
              </div>
            );
          })()}
        </aside>
      </div>
      <Dialog
        open={confirmDiscardOpen}
        onOpenChange={(open) => {
          if (!open) setConfirmDiscardOpen(false);
        }}
      >
        <DialogContent
          closeLabel={wt("Close")}
          className="max-w-md"
          onEscapeKeyDown={(event) => {
            event.stopPropagation();
          }}
          onCloseAutoFocus={(event) => {
            event.preventDefault();
            rootRef.current?.focus({ preventScroll: true });
          }}
        >
          <DialogHeader title={wt("Unsaved")} description={wt("RecordPageDiscardConfirm")} />
          <DialogFooter>
            <Button type="button" variant="outline" onClick={() => setConfirmDiscardOpen(false)}>
              {wt("KeepEditing")}
            </Button>
            <Button
              type="button"
              variant="destructive"
              onClick={() => {
                setConfirmDiscardOpen(false);
                onClose();
              }}
            >
              {wt("Discard")}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </div>
  );
}
