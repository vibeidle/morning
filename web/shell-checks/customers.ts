import type { Page } from "@playwright/test";
import type { FieldInfo, Row, Table, View } from "../src/lib/workspace-rows";

export const customerNotes = "季度客户回访记录 / Follow-up notes. ".repeat(100);
const path = "/data/Customers.data";
const fields: FieldInfo[] = [
  ["name", "Name", "text"], ["industry", "Industry", "select"], ["tags", "Tags", "multiSelect"],
  ["revenue", "Annual revenue", "number"], ["signed", "Signed date", "date"], ["active", "Active", "checkbox"],
  ["website", "Website", "url"], ["owner", "Owner", "relation"], ["notes", "Notes", "text"], ["metadata", "Metadata", "json"],
  ["contact", "Contact", "identity"], ["message", "Source message", "message"], ["session", "Source session", "session"],
  ["brief", "Brief", "file"], ["created", "Created at", "createdAt"], ["updated", "Updated at", "updatedAt"],
  ["creator", "Created by", "createdBy"], ["updater", "Updated by", "updatedBy"],
].map(([id, name, kind], index) => ({ id, name, kind, writable: index < 14, required: id === "name", primary: id === "name",
  description: "", sortable: true, operators: id === "industry" ? ["is"] : ["eq"], groupable: false,
  fullTextEligible: kind === "text", fullTextSelected: id === "notes", orderedIndex: false, membershipIndex: false, config: {},
}));
fields[1].config.options = [{ id: "opt_tech", name: "Technology", color: "blue" }, { id: "opt_mfg", name: "Manufacturing", color: "orange" }];
fields[2].config.options = [{ id: "vip", name: "VIP", color: "red" }];
fields[3].config = { format: "currency", currency: "CNY" };
fields[7].config = { table: "members" };

const order = fields.map(field => field.id);
function view(id: string, name: string, layout: Partial<View["view"]> = {}): View {
  return { isDefault: id === "all", status: "ready", viewETag: `${id}-1`, issues: [],
    view: { id, name, layout: "table", fieldOrder: order, hidden: ["metadata"], widths: {}, sort: [], ...layout } };
}
const views = [view("all", "All customers"), view("compact", "Compact", { hidden: order.filter(id => !["name", "industry", "revenue", "active"].includes(id)), widths: { name: 220, revenue: 110 } }),
  view("revenue", "Revenue ↓", { sort: [{ field: "revenue", desc: true }], widths: { industry: 48 } }),
  view("technology", "Technology", { filter: { op: "is", field: "industry", value: "opt_tech" } })];
const table: Table = { id: "customers", name: "Customers", path, fields, primary: "name", definitionETag: "schema-1", tableETag: "table-1",
  defaultView: views[0], views: views.map(({ view, status, viewETag, isDefault }) => ({ id: view.id, name: view.name, status, viewETag, isDefault })),
  indexes: [], fullText: ["notes"] };
const ownerRefs = {
  rows: Object.fromEntries(Array.from({ length: 20 }, (_, i) => [`member-${i + 1}`, { tableID: "members", title: "Alex Morgan" }])),
};
const rows: Row[] = Array.from({ length: 300 }, (_, index) => {
  const number = String(index + 1).padStart(3, "0"), owner = `member-${1 + index % 20}`;
  return { rowID: `customer-${number}`, etag: `version-${number}`, values: {
    name: `Customer ${number}`, industry: index % 2 ? "opt_mfg" : "opt_tech", tags: ["vip"], revenue: (index + 1) * 1000,
    signed: "2026-11-23", active: index % 2 === 1, website: "https://example.invalid", owner,
    notes: index === 0 ? customerNotes : `Follow-up ${number}`, metadata: { score: index + 1 },
    ...(index % 5 === 0 ? { contact: "morning://channels/ch_work/contacts/alex", message: "morning://channels/ch_work/sessions/room/messages/1", session: "morning://channels/ch_work/sessions/room", brief: "report" } : {}),
    created: "2026-11-21T12:00:00Z", updated: "2026-11-23T12:00:00Z", creator: "fixture", updater: "fixture",
  } };
});

export async function serveCustomers(page: Page) {
  const node = { id: table.id, path, kind: "table", definition: table };
  await page.route("**/api/v1/workspace/**", async route => {
    const url = new URL(route.request().url());
    const reply = (data: unknown) => route.fulfill({ json: { code: "ok", data } });
    if (url.pathname.endsWith("/files") && url.searchParams.get("nodeID") === table.id) return reply(node);
    if (url.pathname.endsWith("/files/list") && url.searchParams.get("path") === "/data") return reply([node]);
    if (url.pathname.endsWith("/tables/customers")) return reply(table);
    if (url.pathname.includes("/customers/views/")) return reply(views.find(entry => entry.view.id === url.pathname.split("/").at(-1)));
    if (url.pathname.endsWith("/customers/rows/query")) {
      const query = route.request().postDataJSON();
      const base = { tableID: table.id, definitionETag: table.definitionETag, fields: query.fields };
      const projected = (values: Row["values"]) => Object.fromEntries(Object.entries(values).filter(([id]) => query.fields.includes(id)));
      const project = (row: Row) => ({ rowID: row.rowID, etag: row.etag, values: projected(row.values) });
      const refsPart = query.cellOnly ? {} : { refs: ownerRefs };
      if (query.rows) return reply({ ...base, ...refsPart, kind: "exact", items: query.rows.map((id: string) => ({ row: project(rows.find(row => row.rowID === id)!) })) });
      const ordered = query.view === "revenue" ? rows.toReversed() : query.view === "technology" ? rows.filter(row => row.values.industry === "opt_tech") : rows;
      const start = Number(query.after || 0), end = start + query.limit;
      return reply({ ...base, ...refsPart, kind: "rows", viewID: query.view, viewETag: `${query.view}-1`, items: ordered.slice(start, end).map(project),
        pagination: { has_more_before: start > 0, has_more_after: end < ordered.length, after_cursor: end < ordered.length ? String(end) : undefined } });
    }
    return route.fallback();
  });
}
