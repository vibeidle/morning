import { client, type Schemas } from "./api";
import { rawResponse, unwrapWorkspace } from "./workspace-values";
import type { FieldInfo, Table, View } from "./workspace-rows";
import type { Receipt } from "./workspace";
import { formatMessage } from "@/locales/format-message";
import { wt } from "@/locales/workspace";

export type Impact = Schemas["http.TableImpactResp"];
export type Kind = Schemas["http.TableFieldInput"]["kind"];
export type Config = Schemas["http.TableConfigInput"];
export type OptionOp = Schemas["http.TableOptionOp"];
export type Settings = Omit<Schemas["http.TableSettingsReq"], "ifDefinitionETag" | "requestID">;

export function tableSettingsRequest(id: string, ifDefinitionETag: string, patch: Settings, requestID: string) {
  return client.PATCH("/api/v1/workspace/tables/{id}", {
    ...rawResponse,
    params: { path: { id } },
    body: { ...patch, ifDefinitionETag, requestID },
  });
}
export type LayoutPatch = Omit<Schemas["http.TablePatchViewReq"], "ifViewETag" | "requestID">;
export type FieldPatch = Pick<
  Schemas["http.TablePatchFieldReq"],
  "name" | "description" | "config" | "optionOps"
>;
export type Change =
  | { action: "convertField"; to: Schemas["http.TableConvertTo"]; replacementPrimary?: string }
  | { action: "removeField"; replacementPrimary?: string }
  | { action: "removeOption"; optionOps: OptionOp[] };
export const kinds: Kind[] = [
  "text",
  "number",
  "select",
  "multiSelect",
  "date",
  "checkbox",
  "url",
  "file",
  "attachment",
  "relation",
  "identity",
  "message",
  "session",
  "createdAt",
  "updatedAt",
  "createdBy",
  "updatedBy",
];
export const colors = [
  "default",
  "gray",
  "brown",
  "orange",
  "yellow",
  "green",
  "blue",
  "purple",
  "pink",
  "red",
] as const;

const AUTO_OPTION_COLOR_START = 2;
const AUTO_OPTION_COLOR_COUNT = 8;

function hashOptionSeed(seed: string): number {
  let hash = 2166136261;
  for (let i = 0; i < seed.length; i++) {
    hash ^= seed.charCodeAt(i);
    hash = Math.imul(hash, 16777619);
  }
  return hash >>> 0;
}

/**
 * Single source of truth for select/multiSelect option color indices (0..9).
 * - Explicit colors (including "gray" -> 1) use their configured palette slot.
 * - Missing or "default" colors automatically map to soft hues option-2..option-9.
 */
export function resolveOptionColorIndex(
  option?: { id?: string; name?: string; color?: string } | null,
  index?: number,
): number {
  const raw = option?.color;
  if (raw && raw !== "default") {
    const explicit = colors.indexOf(raw as (typeof colors)[number]);
    if (explicit > 0) return explicit;
  }
  if (typeof index === "number" && Number.isFinite(index) && index >= 0) {
    return AUTO_OPTION_COLOR_START + (Math.floor(index) % AUTO_OPTION_COLOR_COUNT);
  }
  const seed = option?.id || option?.name || "";
  if (!seed) return AUTO_OPTION_COLOR_START;
  return AUTO_OPTION_COLOR_START + (hashOptionSeed(seed) % AUTO_OPTION_COLOR_COUNT);
}

type TableFilter = Schemas["http.TableFilterInput"];

/** combineTableFilters joins optional table filters with logical AND. */
export function combineTableFilters(...filters: Array<TableFilter | undefined>): TableFilter | undefined {
  const present = filters.filter((item): item is TableFilter => Boolean(item));
  if (present.length === 0) return undefined;
  if (present.length === 1) return present[0];
  return { op: "and", args: present };
}
export const optionKind = (kind: string) => kind === "select" || kind === "multiSelect";
export const normalizeSchemaName = (value: string) => value.replace(/^\p{White_Space}+|(?<!\p{White_Space})\p{White_Space}+$/gu, "").normalize("NFC");
export const primaryEligible = (kind: string, config: Config) =>
  !["relation", "multiSelect", "attachment", "identity", "message", "session"].includes(kind) && !config.multiple;
export const completeOptions = (field: FieldInfo) =>
  !field.optionsPage ||
  (field.optionsPage.complete &&
    field.optionsPage.offset === 0 &&
    (field.config.options?.length ?? 0) === field.optionsPage.total);
export const optionRange = (page: Schemas["http.TableOptionsPageResp"], count: number) =>
  formatMessage(wt("ShowingOptions"), {
    start: page.offset + (count ? 1 : 0), end: page.offset + count, total: page.total,
  });
export const freeName = (base: string, names: string[]) => {
  const used = new Set(names);
  let candidate = base;
  for (let suffix = 2; used.has(candidate); suffix++) candidate = `${base} ${suffix}`;
  return candidate;
};
export const newField = (table: Table, source?: FieldInfo, creation?: Schemas["http.TableFieldInput"]): Schemas["http.TableFieldInput"] => {
  if (creation) return { ...creation, name: normalizeSchemaName(creation.name) };
  if (source && !completeOptions(source)) throw new Error(wt("PartialOptions"));
  return {
    name: freeName(source?.name ?? wt("NewField"), table.fields.map((field) => field.name)),
    kind: (source?.kind ?? "text") as Kind,
    ...(source
      ? {
          description: source.description,
          config: {
            ...source.config,
            options: source.config.options?.map(({ name, color }) => ({ name, color })),
          },
        }
      : {}),
  };
};
export const moveBefore = (ids: string[], id: string, before?: string) => {
  if (id === before || !ids.includes(id) || (before && !ids.includes(before))) return ids;
  const rest = ids.filter((entry) => entry !== id);
  rest.splice(before ? rest.indexOf(before) : rest.length, 0, id);
  return rest;
};
export const firstSort = (view: View, field: string, desc: boolean) => [
  { field, desc },
  ...view.view.sort.filter((entry) => entry.field !== field),
];
export const countKeys = [
  "rows",
  "missing",
  "null",
  "stored",
  "nonEmpty",
  "convertible",
  "unconvertible",
  "clearCount",
  "takeoverCount",
  "affectedRows",
] as const;
export function fieldRequest(table: Table, fid: string, change: Change, requestID?: string, flags?: { preview?: boolean; force?: boolean; ifTableMatch?: string }) {
  const path = { id: table.id, fid },
    guard = { ifDefinitionETag: table.definitionETag, ...flags };
  if (change.action === "removeField")
    return client.DELETE("/api/v1/workspace/tables/{id}/fields/{fid}", {
      ...rawResponse,
      params: {
        path,
        query: { ...guard, replacementPrimary: change.replacementPrimary },
        header: { "Idempotency-Key": requestID },
      },
    });
  if (change.action === "convertField")
    return client.POST("/api/v1/workspace/tables/{id}/fields/{fid}/convert", {
      ...rawResponse,
      params: { path },
      body: { ...guard, to: change.to, replacementPrimary: change.replacementPrimary, requestID },
    });
  return client.PATCH("/api/v1/workspace/tables/{id}/fields/{fid}", {
    ...rawResponse,
    params: { path },
    body: { ...guard, optionOps: change.optionOps, requestID },
  });
}
export async function previewField(table: Table, field: FieldInfo, change: Change) {
  const impact = await unwrapWorkspace<Impact>(fieldRequest(table, field.id, change, undefined, { preview: true }));
  return admitFieldImpact(table, field, change, impact);
}
export function admitFieldImpact(table: Table, field: FieldInfo, change: Change, impact?: Impact) {
  if (
    impact?.kind !== "preview" ||
    impact.action !== change.action ||
    impact.tableID !== table.id ||
    impact.path !== table.path ||
    impact.definitionETag !== table.definitionETag ||
    impact.fieldID !== field.id ||
    !impact.tableETag ||
    typeof impact.requiresClear !== "boolean" ||
    !countKeys.every((key) => Number.isInteger(impact.counts?.[key]) && impact.counts[key] >= 0) ||
    ![
      impact.blockers,
      impact.views,
      impact.samples,
      impact.indexes,
      impact.fullText,
      impact.newOptions,
      impact.dependents,
    ].every(Array.isArray)
  )
    throw new Error(wt("ReadMismatch"));
  return impact;
}
export function committedItem(receipt: Receipt | undefined, id: string, action: string, request: string) {
  const item = receipt?.items?.[0];
  if (
    receipt?.status !== "committed" ||
    receipt.committed !== true ||
    receipt.requestID !== request ||
    receipt.items?.length !== 1 ||
    item?.nodeID !== id ||
    item.action !== action ||
    !(item.status === "applied" || item.status === "unchanged")
  )
    throw new Error(wt("ReadMismatch"));
  return item;
}
