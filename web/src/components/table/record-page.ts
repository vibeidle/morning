import type { Schemas } from "@/lib/api";
import type { FieldInfo, Table } from "@/lib/workspace-rows";

export const AUTO_LONG_TEXT_SAMPLE_LIMIT = 50;

export type RecordPageMode = "side_peek" | "center_modal" | "full_page";
export type RecordPagePreset = "single_column" | "two_column" | "doc_first" | "grouped";
export type RecordPageTitleSize = "default" | "large";
export type RecordPageSectionTitleSize = "sm" | "md" | "lg";
export type RecordPageDirection = "vertical" | "horizontal";
export type RecordPageAlign = "left" | "stretch";
export type RecordPageLabelPosition = "side" | "top";
export type RecordPageTone = "none" | "muted" | "blue" | "warm";
export type RecordPageSection = Schemas["http.RecordPageSectionResp"];
export type RecordPageConfig = Schemas["http.RecordPageConfigResp"];
export type RecordPageConfigInput = Schemas["http.RecordPageConfigInput"];

export type RecordPagePresetLabels = {
  basic: string;
  content: string;
  details: string;
  relations: string;
};

const SCALAR_HEADER_KINDS = new Set([
  "select",
  "multiSelect",
  "date",
  "checkbox",
  "number",
  "identity",
  "url",
  "createdAt",
  "updatedAt",
  "createdBy",
  "updatedBy",
]);

const RELATION_OR_ASSET_KINDS = new Set(["relation", "attachment", "file"]);

export type EffectiveRecordPageMode = "side_peek" | "full_page";

export function effectiveRecordPageMode(
  config: RecordPageConfig | undefined,
  fullPage?: boolean,
): EffectiveRecordPageMode {
  if (fullPage) return "full_page";
  const mode = config?.mode;
  if (mode === "center_modal" || mode === "full_page") {
    return "full_page";
  }
  return "side_peek";
}

/**
 * Classifies whether a text field should render as a full-width long-text reading section
 * or a compact top property based on view-independent sample rows.
 */
export function classifyTextFieldDisplay(
  field: FieldInfo,
  sampleValues: readonly unknown[],
  truncatedCount = 0,
): "long" | "short" {
  const explicit = (field.config as { display?: unknown } | undefined)?.display;
  if (explicit === "long" || explicit === "short") return explicit;
  if (field.kind !== "text") return "short";
  const nonEmpty: string[] = [];
  for (const val of sampleValues) {
    if (typeof val === "string" && val.trim().length > 0) {
      nonEmpty.push(val);
    }
  }
  const safeTruncated = Math.max(0, Math.floor(truncatedCount));
  const totalNonEmpty = Math.max(nonEmpty.length, safeTruncated);
  if (totalNonEmpty === 0) return "short";
  let longByText = 0;
  for (const text of nonEmpty) {
    if (text.length >= 120 || (text.includes("\n") && text.length >= 40)) {
      longByText++;
    }
  }
  const longCount = Math.max(longByText, safeTruncated);
  return longCount / totalNonEmpty >= 0.2 ? "long" : "short";
}

/**
 * Converts standalone CJK bracketed heading lines outside fenced code blocks
 * into Markdown H3 headings for display-only rendering without mutating stored text.
 */
export function formatRecordLongTextForMarkdown(raw: string): string {
  const lines = raw.replace(/\r\n?/g, "\n").split("\n");
  let fenceChar: "`" | "~" | null = null;
  let fenceLen = 0;
  const out = lines.map((line) => {
    const trimmed = line.trim();
    const fenceMatch = /^(`{3,}|~{3,})/.exec(trimmed);
    if (fenceMatch) {
      const marker = fenceMatch[1];
      const ch = marker[0] as "`" | "~";
      if (!fenceChar) {
        fenceChar = ch;
        fenceLen = marker.length;
      } else if (fenceChar === ch && marker.length >= fenceLen && trimmed.slice(marker.length).trim() === "") {
        fenceChar = null;
        fenceLen = 0;
      }
      return line;
    }
    if (!fenceChar) {
      const headingMatch = /^【([^】\n]{1,40})】$/.exec(trimmed);
      if (headingMatch) {
        return `### ${headingMatch[1].trim()}`;
      }
    }
    return line;
  });
  return out.join("\n");
}

export function resolveRecordPageTitleField(
  table: Table,
  config?: RecordPageConfig,
): FieldInfo | undefined {
  const configured = config?.titleFieldID
    ? table.fields.find((field) => field.id === config.titleFieldID)
    : undefined;
  if (configured) return configured;
  return table.fields.find((field) => field.id === table.primary);
}

export function hasCustomRecordPageLayout(config: RecordPageConfig | undefined): boolean {
  return Boolean(config?.sections && config.sections.length > 0);
}

export type ResolvedRecordPageSection = {
  id: string;
  title: string;
  showTitle: boolean;
  titleSize: RecordPageSectionTitleSize;
  direction: RecordPageDirection;
  align: RecordPageAlign;
  columns: 1 | 2;
  labelPosition: RecordPageLabelPosition;
  showFieldName: boolean;
  showFieldIcon: boolean;
  tone: RecordPageTone;
  bordered: boolean;
  collapsed: boolean;
  fields: FieldInfo[];
};

export type ResolvedRecordPageLayout = {
  hasCustomLayout: boolean;
  titleField?: FieldInfo;
  titleSize: RecordPageTitleSize;
  followViewHidden: boolean;
  sections: ResolvedRecordPageSection[];
  otherFields: FieldInfo[];
};

export function normalizeSection(sec: RecordPageSection): Omit<ResolvedRecordPageSection, "fields"> & { fieldIDs: string[] } {
  const title = (sec.title ?? "").trim();
  const showTitle = sec.showTitle ?? title.length > 0;
  const direction: RecordPageDirection = sec.direction === "horizontal" ? "horizontal" : "vertical";
  const align: RecordPageAlign = sec.align === "stretch" ? "stretch" : "left";
  const columns: 1 | 2 = direction === "horizontal" ? 1 : sec.columns === 2 ? 2 : 1;
  const titleSize: RecordPageSectionTitleSize =
    sec.titleSize === "sm" || sec.titleSize === "lg" ? sec.titleSize : "md";
  const labelPosition: RecordPageLabelPosition = sec.labelPosition === "top" ? "top" : "side";
  const tone: RecordPageTone =
    sec.tone === "muted" || sec.tone === "blue" || sec.tone === "warm" ? sec.tone : "none";
  return {
    id: sec.id,
    title,
    showTitle,
    titleSize,
    direction,
    align,
    columns,
    labelPosition,
    showFieldName: sec.showFieldName !== false,
    showFieldIcon: sec.showFieldIcon !== false,
    tone,
    bordered: !!sec.bordered,
    collapsed: showTitle && title.length > 0 ? !!sec.collapsed : false,
    fieldIDs: [...(sec.fieldIDs ?? [])],
  };
}

export function resolveRecordPageLayout(
  table: Table,
  orderedFields: FieldInfo[],
  configOverride?: RecordPageConfig,
  viewHiddenIDs?: readonly string[],
): ResolvedRecordPageLayout {
  const config = configOverride !== undefined ? configOverride : table.recordPage;
  const titleField = resolveRecordPageTitleField(table, config);
  const titleSize: RecordPageTitleSize = config?.titleSize === "large" ? "large" : "default";
  const followViewHidden = !!config?.followViewHidden;
  const hiddenSet = new Set(viewHiddenIDs ?? []);

  const byID = new Map<string, FieldInfo>();
  for (const field of table.fields) {
    byID.set(field.id, field);
  }

  const allOrdered: FieldInfo[] = [];
  const orderedSeen = new Set<string>();
  for (const field of orderedFields) {
    if (field.id === titleField?.id || orderedSeen.has(field.id)) continue;
    orderedSeen.add(field.id);
    allOrdered.push(field);
  }
  for (const field of table.fields) {
    if (field.id === titleField?.id || orderedSeen.has(field.id)) continue;
    orderedSeen.add(field.id);
    allOrdered.push(field);
  }

  if (!hasCustomRecordPageLayout(config)) {
    return {
      hasCustomLayout: false,
      titleField,
      titleSize,
      followViewHidden,
      sections: [],
      otherFields: allOrdered,
    };
  }

  const assigned = new Set<string>();
  const sections: ResolvedRecordPageSection[] = [];
  for (const raw of config?.sections ?? []) {
    const norm = normalizeSection(raw);
    const secFields: FieldInfo[] = [];
    for (const id of norm.fieldIDs) {
      const field = byID.get(id);
      if (!field || assigned.has(id)) continue;
      assigned.add(id);
      if (followViewHidden && hiddenSet.has(id)) continue;
      secFields.push(field);
    }
    sections.push({
      id: norm.id,
      title: norm.title,
      showTitle: norm.showTitle,
      titleSize: norm.titleSize,
      direction: norm.direction,
      align: norm.align,
      columns: norm.columns,
      labelPosition: norm.labelPosition,
      showFieldName: norm.showFieldName,
      showFieldIcon: norm.showFieldIcon,
      tone: norm.tone,
      bordered: norm.bordered,
      collapsed: norm.collapsed,
      fields: secFields,
    });
  }

  const otherFields = allOrdered.filter((field) => !assigned.has(field.id));

  return {
    hasCustomLayout: true,
    titleField,
    titleSize,
    followViewHidden,
    sections,
    otherFields,
  };
}

export function resolveTimelineBodyField(
  table: Table,
  visibleFields: readonly FieldInfo[],
): FieldInfo | undefined {
  const visibleByID = new Map(visibleFields.map((field) => [field.id, field]));
  for (const sec of table.recordPage?.sections ?? []) {
    if (sec.labelPosition !== "top") continue;
    for (const id of sec.fieldIDs ?? []) {
      const field = visibleByID.get(id);
      if (field && field.kind === "text" && field.id !== table.primary) {
        return field;
      }
    }
  }
  return visibleFields.find((field) => field.id !== table.primary && field.kind === "text");
}

export function buildRecordPagePreset(
  table: Table,
  preset: RecordPagePreset,
  labels: RecordPagePresetLabels = {
    basic: "Basic information",
    content: "Content",
    details: "Additional properties",
    relations: "Relations & attachments",
  },
): RecordPageConfig {
  const mode: RecordPageMode = effectiveRecordPageMode(table.recordPage);
  const titleField = resolveRecordPageTitleField(table, table.recordPage);
  const nonTitle = table.fields.filter((field) => field.id !== titleField?.id);
  const baseFlags: RecordPageConfig = {
    mode,
    preset,
    ...(table.recordPage?.titleFieldID ? { titleFieldID: table.recordPage.titleFieldID } : {}),
    titleSize: table.recordPage?.titleSize === "large" ? "large" : "default",
    followViewHidden: !!table.recordPage?.followViewHidden,
    showBacklinks: table.recordPage?.showBacklinks ?? true,
    showPlugins: table.recordPage?.showPlugins ?? true,
  };

  if (preset === "single_column") {
    return {
      ...baseFlags,
      sections: [
        {
          id: "sec_main",
          title: "",
          showTitle: false,
          titleSize: "md",
          direction: "vertical",
          columns: 1,
          labelPosition: "side",
          showFieldName: true,
          showFieldIcon: true,
          tone: "none",
          bordered: false,
          fieldIDs: nonTitle.map((field) => field.id),
        },
      ],
    };
  }

  if (preset === "two_column") {
    return {
      ...baseFlags,
      sections: [
        {
          id: "sec_two_col",
          title: "",
          showTitle: false,
          titleSize: "md",
          direction: "vertical",
          columns: 2,
          labelPosition: "side",
          showFieldName: true,
          showFieldIcon: true,
          tone: "none",
          bordered: false,
          fieldIDs: nonTitle.map((field) => field.id),
        },
      ],
    };
  }

  if (preset === "doc_first") {
    const proseFields = nonTitle.filter((field) => field.kind === "text").slice(0, 3);
    const proseIDs = new Set(proseFields.map((field) => field.id));
    const remaining = nonTitle.filter((field) => !proseIDs.has(field.id));
    const preferredHeader = remaining.filter((field) => SCALAR_HEADER_KINDS.has(field.kind));
    const fallbackHeader = remaining.filter((field) => !SCALAR_HEADER_KINDS.has(field.kind));
    const headerFields = [...preferredHeader, ...fallbackHeader].slice(0, 4);
    const headerSet = new Set(headerFields.map((field) => field.id));
    const detailFields = remaining.filter((field) => !headerSet.has(field.id));

    const sections: RecordPageSection[] = [];
    if (headerFields.length > 0) {
      sections.push({
        id: "sec_summary",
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
        fieldIDs: headerFields.map((field) => field.id),
      });
    }
    proseFields.forEach((field, index) => {
      sections.push({
        id: `sec_body_${index + 1}`,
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
        fieldIDs: [field.id],
      });
    });
    if (detailFields.length > 0) {
      sections.push({
        id: "sec_details",
        title: labels.details,
        showTitle: true,
        titleSize: "md",
        direction: "vertical",
        columns: 2,
        labelPosition: "side",
        showFieldName: true,
        showFieldIcon: true,
        tone: "none",
        bordered: true,
        fieldIDs: detailFields.map((field) => field.id),
      });
    }
    return {
      ...baseFlags,
      sections,
    };
  }

  const relationFields = nonTitle.filter((field) => RELATION_OR_ASSET_KINDS.has(field.kind));
  const textFields = nonTitle.filter((field) => field.kind === "text");
  const scalarFields = nonTitle.filter(
    (field) => !RELATION_OR_ASSET_KINDS.has(field.kind) && field.kind !== "text",
  );
  const sections: RecordPageSection[] = [];
  if (scalarFields.length > 0) {
    sections.push({
      id: "sec_basic",
      title: labels.basic,
      showTitle: true,
      titleSize: "md",
      direction: "vertical",
      columns: 2,
      labelPosition: "side",
      showFieldName: true,
      showFieldIcon: true,
      tone: "none",
      bordered: true,
      fieldIDs: scalarFields.map((field) => field.id),
    });
  }
  if (textFields.length > 0) {
    sections.push({
      id: "sec_content",
      title: labels.content,
      showTitle: true,
      titleSize: "md",
      direction: "vertical",
      columns: 1,
      labelPosition: "top",
      showFieldName: true,
      showFieldIcon: true,
      tone: "none",
      bordered: true,
      fieldIDs: textFields.map((field) => field.id),
    });
  }
  if (relationFields.length > 0) {
    sections.push({
      id: "sec_relations",
      title: labels.relations,
      showTitle: true,
      titleSize: "md",
      direction: "vertical",
      columns: 1,
      labelPosition: "side",
      showFieldName: true,
      showFieldIcon: true,
      tone: "muted",
      bordered: true,
      fieldIDs: relationFields.map((field) => field.id),
    });
  }
  return {
    ...baseFlags,
    sections,
  };
}

export function toRecordPageInput(config: RecordPageConfig): RecordPageConfigInput {
  return {
    ...(config.mode ? { mode: config.mode } : {}),
    ...(config.preset ? { preset: config.preset } : {}),
    ...(config.titleFieldID ? { titleFieldID: config.titleFieldID } : {}),
    ...(config.titleSize ? { titleSize: config.titleSize } : {}),
    ...(config.followViewHidden ? { followViewHidden: true } : {}),
    showBacklinks: config.showBacklinks ?? true,
    showPlugins: config.showPlugins ?? true,
    ...(config.sections && config.sections.length > 0
      ? {
          sections: config.sections.map((sec) => {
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
              ...(norm.bordered ? { bordered: true } : {}),
              ...(norm.collapsed ? { collapsed: true } : {}),
              fieldIDs: norm.fieldIDs,
            };
          }),
        }
      : {}),
  };
}
