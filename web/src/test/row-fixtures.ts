import type { Schemas } from "@/lib/api";
import type { FieldInfo, Table } from "@/lib/workspace-rows";
import { beforeAll, vi } from "vitest";

export function fieldHeaders(table: Table, ids: string[] = []): Schemas["http.TableFieldHeaderResp"][] {
  return ids.map(id => {
    const field = table.fields.find(entry => entry.id === id);
    return { id, name: field?.name ?? id, kind: field?.kind ?? "text" };
  });
}

beforeAll(() => {
  if (!window.matchMedia)
    vi.stubGlobal("matchMedia", (media: string) => ({
      media,
      matches: true,
      addEventListener() {},
      removeEventListener() {},
    }));
});

export function rowField(id: string, name: string, kind: string): FieldInfo {
  return {
    id,
    name,
    kind,
    writable: true,
    config: {},
    description: "",
    operators: [],
    sortable: true,
    groupable: false,
    orderedIndex: false,
    membershipIndex: false,
    fullTextEligible: false,
    fullTextSelected: false,
  };
}
export const tableFixture: Table = {
  id: "orders",
  path: "/topic/orders.data",
  name: "Orders",
  definitionETag: "d1",
  tableETag: "t1",
  fields: [
    rowField("name", "Name", "text"),
    rowField("amount", "Amount", "number"),
    rowField("score", "Score", "number"),
  ],
  primary: "name",
  indexes: [],
  fullText: [],
  defaultView: {
    view: {
      id: "default",
      name: "Orders",
      layout: "table",
      fieldOrder: ["name", "amount", "score"],
      hidden: ["score"],
      widths: {},
      sort: [],
    },
    isDefault: true,
    status: "ready",
    issues: [],
    viewETag: "dv1",
    queryRev: "dq1",
  },
  views: [
    {
      id: "default",
      name: "Orders",
      status: "ready",
      isDefault: true,
      viewETag: "dv1",
      queryRev: "dq1",
    },
    {
      id: "follow",
      name: "Follow-up",
      status: "ready",
      isDefault: false,
      viewETag: "v1",
      queryRev: "fq1",
    },
  ],
};
export const gridNode = {
  id: tableFixture.id,
  path: tableFixture.path,
  kind: "table",
  definition: tableFixture,
};
