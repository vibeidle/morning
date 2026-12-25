import type { Page } from "@playwright/test";
import type { WorkspaceNode } from "../src/lib/workspace";
import type { Table } from "../src/lib/workspace-rows";

export const report = {
  id: "node_report", kind: "document", path: "/topic/reports/q1.md", etag: "q1-displayed-1",
  content: `# Quarterly report

The team reviewed customer activity for the first quarter.

## Summary

> Renewals led the quarter.

| Region | Renewals |
| --- | --- |
| North | 24 |

### Next steps

- [x] Verify totals
- [ ] Contact customers

[Customer table](/topic/tables/current.data)

[Deleted report](morning://files/node_missing)

${"Quarterly observations and follow-up notes.\n\n".repeat(16)}End of report.
`,
  links: [
    { input: "morning://files/node_customers", reference: "morning://files/node_customers", path: "/topic/tables/current.data", state: "resolved" },
    { input: "morning://files/node_missing", reference: "morning://files/node_missing", state: "broken" },
  ],
} satisfies WorkspaceNode;

export async function serveReport(page: Page) {
  const table = { id: "node_customers", kind: "table", path: "/topic/tables/current.data", etag: "table-node-1", links: [] };
  const replacement = { id: "node_replacement", kind: "document", path: "/topic/reports/deleted.md", etag: "replacement-1", content: "Replacement document", links: [] };
  const view = { id: "all", name: "Customers", isDefault: true, viewETag: "view-1", status: "ready" };
  const definition: Table = { id: table.id, path: table.path, name: "Customer directory", definitionETag: "definition-1", tableETag: "rows-1", primary: "name", indexes: [], fullText: [],
    fields: [{ id: "name", name: "Name", kind: "text", writable: true, primary: true, description: "", config: {}, operators: ["eq", "ne", "contains"],
      sortable: true, groupable: false, orderedIndex: false, membershipIndex: false, fullTextEligible: true, fullTextSelected: false }],
    views: [view], defaultView: { isDefault: true, viewETag: view.viewETag, status: "ready", issues: [], view: { id: view.id, name: view.name, layout: "table", fieldOrder: ["name"], hidden: [], widths: {}, sort: [] } } };
  await page.route("**/api/v1/workspace/**", route => {
    const url = new URL(route.request().url());
    const reply = (data: unknown) => route.fulfill({ json: { code: "ok", data } });
    if (url.pathname.endsWith("/files") && route.request().method() === "GET") {
      const node = [report, { ...table, definition }, replacement].find(item => item.id === url.searchParams.get("nodeID") || item.path === url.searchParams.get("path"));
      return node ? reply(node) : route.fulfill({ status: 404, json: { code: "workspace.not_found", message: "Workspace node not found", data: { code: "not_found" } } });
    }
    if (url.pathname.endsWith("/tables/node_customers")) return reply(definition);
    if (url.pathname.endsWith("/tables/node_customers/rows/query")) return reply({ kind: "rows", tableID: table.id, definitionETag: definition.definitionETag,
      viewID: view.id, viewETag: view.viewETag, fields: ["name"], items: [], pagination: { has_more_before: false, has_more_after: false } });
    return route.fallback();
  });
}
