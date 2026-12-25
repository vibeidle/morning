export function echo({ label }) {
  return { label };
}

export function status_field({ table }) {
  return morning.call("table.schema", { table, fields: ["Status"], full: true });
}

export function list_items({ table, fields }) {
  return morning.call("table.query", { table, fields, limit: 100 });
}

export function save_item({ table, requestID, updates }) {
  return morning.call("table.upsert", { table, requestID, updates });
}
