import type { operations } from './schema';

type Body<T extends { requestBody: { content: { 'application/json': unknown } } }> = T['requestBody']['content']['application/json'];
type Reads = operations['queryWorkspaceRows'];
const requests: Body<Reads>[] = [
  { view: 'view_demo', fields: [], filter: { op: 'and', args: [{ field: 'Status', op: 'is', value: 'Won' }] } },
  { rows: ['row_demo', 'row_other'], expand: [{ field: 'Contacts', fields: 'all' }] },
  { aggregate: [{ name: 'count', op: 'count' }, { name: 'revenue', op: 'sum', field: 'Amount' }] },
];
const batch: Body<operations['workspaceBatch']> = { items: [
  { kind: 'table_insert', table: '/data/customers.data', rows: [{ Customer: 'A', Extra: [0, null] }], refs: ['new'] },
  { kind: 'table_update', table: '/data/customers.data', updates: [{ row: { batchRef: 'new' }, set: { Amount: 0 } }], returning: { fields: ['Amount'] } },
] };

function read(result: Reads['responses'][200]['content']['application/json']['data']) {
  if (!result) throw new Error('Missing row query result');
  switch (result.kind) {
    case 'rows': return [result.definitionETag, result.viewETag, result.pagination, result.items.map(row => row.values)];
    case 'exact': return result.items.map(item => item.row?.rowID ?? item.error?.code);
    case 'aggregate': return [result.items, result.pagination];
    default: return result satisfies never;
  }
}
void [requests, batch, read];
