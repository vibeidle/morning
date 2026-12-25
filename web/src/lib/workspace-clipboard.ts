import { formatMessage } from "@/locales/format-message";
import { wt } from "@/locales/workspace";
import type { Schemas } from "./api";
import { validTypeID } from "./file-reference";
import { parseChannelReference, validIdentityReference } from "./workspace";
import { completeOptions, normalizeSchemaName, optionKind } from "./workspace-fields";
import { copyCell, exactNumber, inlineWritable, parseInput, referenceKind, rowTitle, sameCell, updateRow, type Changes, type FieldInfo, type Row, type Table, type Update } from "./workspace-rows";

export type PasteErrorCode =
  | "choose_again"
  | "paste_rows_limit"
  | "paste_columns_limit"
  | "unclosed_cell"
  | "jagged_paste"
  | "invalid_tsv"
  | "read_only_field"
  | "partial_options"
  | "invalid_number"
  | "invalid_date"
  | "invalid_reference"
  | "invalid_array"
  | "duplicate_value"
  | "unknown_option"
  | "invalid_value";

export type PasteErrorDetail = {
  code: PasteErrorCode;
  row?: number;
  field?: string;
  actual?: number;
  limit?: number;
};

export class PasteError extends Error {
  readonly detail: PasteErrorDetail;
  constructor(detail: PasteErrorDetail, message: string) {
    super(message);
    this.name = "PasteError";
    this.detail = detail;
  }
}

export function formatPasteError(detail: PasteErrorDetail): string {
  const reason = (() => {
    switch (detail.code) {
      case "choose_again": return wt("ChooseAgain");
      case "paste_rows_limit": return formatMessage(wt("PasteRowLimit"), { actual: detail.actual ?? 0, limit: detail.limit ?? 100 });
      case "paste_columns_limit": return formatMessage(wt("PasteColumnLimit"), { actual: detail.actual ?? 0, limit: detail.limit ?? 0 });
      case "unclosed_cell": return wt("UnclosedCell");
      case "jagged_paste": return wt("JaggedPaste");
      case "invalid_tsv": return wt("PasteInvalidFormat");
      case "read_only_field": return wt("PasteReadOnlyField");
      case "partial_options": return wt("PartialOptions");
      case "invalid_number": return wt("InvalidNumber");
      case "invalid_date": return wt("InvalidDate");
      case "invalid_reference": return wt("PasteInvalidReference");
      case "invalid_array": return wt("PasteInvalidArray");
      case "duplicate_value": return wt("PasteDuplicateOption");
      case "unknown_option": return wt("PasteUnknownOption");
      case "invalid_value": return wt("PasteInvalidValue");
    }
  })();
  if (detail.row === undefined) return reason;
  return detail.field ? `${wt("Row")} ${detail.row} · ${detail.field}: ${reason}` : `${wt("Row")} ${detail.row}: ${reason}`;
}

function located(row: number, field: string, code: PasteErrorCode, message?: string, limits?: { actual: number; limit: number }) {
  const detail: PasteErrorDetail = { code, row: row + 1, field, ...limits };
  return new PasteError(detail, `${wt("Row")} ${row + 1} · ${field}: ${message ?? code}`);
}

export function parseTSV(text: string): string[][] {
  const rows: string[][] = [];
  let offset = 0;
  do {
    const row: string[] = [];
    for (;;) {
      let value = "";
      if (text[offset] === '"') {
        offset++;
        for (;;) {
          const quote = text.indexOf('"', offset);
          if (quote < 0) throw located(rows.length, String(row.length + 1), "unclosed_cell", wt("UnclosedCell"));
          value += text.slice(offset, quote);
          offset = quote + 1;
          if (text[offset] !== '"') break;
          value += '"';
          offset++;
        }
      } else {
        const start = offset;
        while (offset < text.length && !"\t\r\n".includes(text[offset])) {
          if (text[offset] === '"') throw located(rows.length, String(row.length + 1), "invalid_tsv");
          offset++;
        }
        value = text.slice(start, offset);
      }
      row.push(value);
      if (text[offset] !== "\t") break;
      offset++;
    }
    if (rows.length && row.length !== rows[0].length)
      throw located(rows.length, String(Math.min(row.length, rows[0].length) + 1), "jagged_paste", wt("JaggedPaste"));
    if (offset < text.length) {
      if (text[offset] === "\r") {
        offset++;
        if (text[offset] === "\n") offset++;
      } else if (text[offset] === "\n") {
        offset++;
      } else {
        throw located(rows.length, String(row.length), "invalid_tsv");
      }
    }
    rows.push(row);
  } while (offset < text.length);
  return rows;
}

function clipboardValue(field: FieldInfo, value: unknown): string {
  if (!optionKind(field.kind) || value == null) return copyCell(field, value);
  const lookup = (id: unknown) => {
    const option = field.config.options?.find((entry) => entry.id === id);
    if (!option) throw new Error(`${field.name}: ${wt("PartialOptions")}`);
    return option.name;
  };
  return Array.isArray(value) ? JSON.stringify(value.map(lookup)) : lookup(value);
}

export function copyTSV(rows: Row[], fields: FieldInfo[]) {
  return rows.map((row, index) => fields.map((field) => {
    const text = clipboardValue(field, row.values[field.id]);
    if (!text && fields.length === 1 && index > 0 && index === rows.length - 1) return '""';
    return /[\t\r\n"]/.test(text) ? `"${text.replaceAll('"', '""')}"` : text;
  }).join("\t")).join("\n");
}

function validReference(field: FieldInfo, value: string) {
  switch (field.kind) {
    case "file": return validTypeID(value, "node");
    case "relation": return validTypeID(value, "row");
    case "identity": return validIdentityReference(value);
    case "message": return parseChannelReference(value)?.kind === "message";
    case "session": return parseChannelReference(value)?.kind === "session";
    default: return true;
  }
}

function readPosition(field: FieldInfo, text: string, inserting: boolean, create: (name: string) => void): unknown {
  if (!inlineWritable(field)) throw new PasteError({ code: "read_only_field" }, "read_only_field");
  if (!text) return !inserting && field.kind === "text" ? "" : undefined;
  if (field.kind === "number") {
    try { return exactNumber(text, field.config.format === "integer"); }
    catch { throw new PasteError({ code: "invalid_number" }, "invalid_number"); }
  }
  const reference = referenceKind(field.kind), invalid: PasteErrorCode = reference ? "invalid_reference" : "invalid_value";
  if (/\u0000|\p{Cs}/u.test(text)) throw new PasteError({ code: invalid }, invalid);
  const member = (value: unknown) => {
    if (typeof value !== "string" || /\u0000|\p{Cs}/u.test(value)) throw new PasteError({ code: invalid }, invalid);
    if (optionKind(field.kind)) {
      if (!completeOptions(field)) throw new PasteError({ code: "partial_options" }, wt("PartialOptions"));
      const name = normalizeSchemaName(value);
      const known = field.config.options?.find((option) => option.name === name || option.id === name);
      if (known) return known.id;
      if (!name || /\p{Cc}/u.test(name) || validTypeID(name, "opt")) throw new PasteError({ code: "unknown_option" }, "unknown_option");
      create(name);
      return name;
    }
    if (!validReference(field, value)) throw new PasteError({ code: "invalid_reference" }, "invalid_reference");
    try {
      return parseInput(field, value);
    } catch (err) {
      const code: PasteErrorCode = field.kind === "date" ? "invalid_date" : invalid;
      throw new PasteError({ code }, err instanceof Error ? err.message : code);
    }
  };
  if (field.kind === "multiSelect" || field.config.multiple) {
    let array: unknown;
    const arrayCode: PasteErrorCode = reference ? invalid : "invalid_array";
    try { array = JSON.parse(text); } catch { throw new PasteError({ code: arrayCode }, arrayCode); }
    if (!Array.isArray(array)) throw new PasteError({ code: arrayCode }, arrayCode);
    const values = array.map(member);
    if (field.kind === "multiSelect" && new Set(values).size !== values.length) throw new PasteError({ code: "duplicate_value" }, "duplicate_value");
    return values;
  }
  return member(text);
}

export function planPaste(table: Table, rows: Row[], fields: FieldInfo[], start: [number, number], text: string, end = start) {
  const source = parseTSV(text), fill = source.length === 1 && source[0].length === 1;
  const top = fill ? Math.min(start[0], end[0]) : start[0], left = fill ? Math.min(start[1], end[1]) : start[1];
  const height = fill ? Math.abs(end[0] - start[0]) + 1 : source.length, width = fill ? Math.abs(end[1] - start[1]) + 1 : source[0].length;
  if (top < 0 || top > rows.length || left < 0 || !fields[left]) throw new PasteError({ code: "choose_again" }, wt("ChooseAgain"));
  if (height > 100) throw located(top, fields[left].name, "paste_rows_limit", `${wt("PasteRows")}: ${height} / 100`, { actual: height, limit: 100 });
  if (left + width > fields.length) throw located(top, fields[left].name, "paste_columns_limit", `${wt("PasteColumns")}: ${width} / ${fields.length - left}`, { actual: width, limit: fields.length - left });
  const updates: Update[] = [], inserts: Row["values"][] = [], losses: string[] = [], plannedChanges: { rowID: string; field: FieldInfo; original: unknown; value: unknown; draft: string; createOptions?: boolean }[] = [], destinations: { rowID: string; field: FieldInfo }[] = [];
  const names = new Map<string, Set<string>>();
  let updateCreates = false, insertCreates = false, changed = false;
  for (let offset = 0; offset < height; offset++) {
    const index = top + offset, row = rows[index], covered: Changes = {}, changes: Changes = {}, values: Row["values"] = {};
    for (let col = 0; col < width; col++) {
      const field = fields[left + col], id = field.id, original = row?.values[id];
      let createOption = false;
      let value: unknown;
      try {
        value = readPosition(field, fill ? source[0][0] : source[offset][col], !row, (name) => {
          if (!names.has(field.name)) names.set(field.name, new Set());
          names.get(field.name)!.add(name);
          createOption = true;
          if (row) updateCreates = true; else insertCreates = true;
        });
      } catch (err) {
        if (err instanceof PasteError) throw located(index, field.name, err.detail.code, err.message);
        throw located(index, field.name, "invalid_value", (err as Error).message);
      }
      if (value !== undefined) values[id] = value;
      if (!row) continue;
      destinations.push({ rowID: row.rowID, field });
      covered[id] = { field, value, original };
      if (sameCell(original, value)) continue;
      changes[id] = covered[id];
      changed = true;
      const draft = fill ? source[0][0] : source[offset][col];
      plannedChanges.push({ rowID: row.rowID, field, original, value, draft, ...(createOption ? { createOptions: true } : {}) });
      if (original !== undefined && (value === undefined || value === "" || (Array.isArray(value) && !value.length))) {
        const title = rowTitle(table, row);
        const before = optionKind(field.kind) && original != null ? clipboardValue(field, original) : JSON.stringify(original);
        losses.push(`${title === row.rowID ? title : `${title} · ${row.rowID}`} · ${field.name}: ${before} → ${value === undefined ? wt("NotSet") : JSON.stringify(value)}`);
      }
    }
    if (row) {
      const first = fields[left].id;
      updates.push(updateRow(row.rowID, Object.keys(changes).length ? changes : { [first]: covered[first] }, covered));
    } else {
      inserts.push(values);
    }
  }
  const create = { createOptions: true, ifDefinitionETag: table.definitionETag };
  const items: Schemas["http.TableApplyItem"][] = [];
  if (updates.length && (changed || inserts.length)) items.push({ kind: "table_update", table: table.id, updates, ...(updateCreates ? create : {}) });
  if (inserts.length) items.push({ kind: "table_insert", table: table.id, rows: inserts, ...(insertCreates ? create : {}) });
  return { items, updates, changes: plannedChanges, destinations, top, updated: updates.length, appended: inserts.length, losses, options: Array.from(names).flatMap(([field, entries]) => Array.from(entries, (name) => `${field} · ${name}`)) };
}
