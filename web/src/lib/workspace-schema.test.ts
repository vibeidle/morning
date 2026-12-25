import Ajv from 'ajv';
import { expect, test } from 'vitest';
import spec from '../../../internal/morning/docs/openapi.json';

test('the generated query body selects exactly one public operation', () => {
  const ajv = new Ajv({ unknownFormats: 'ignore' });
  const body = spec.paths['/api/v1/workspace/tables/{id}/rows/query'].post.requestBody.content['application/json'].schema;
  const compile = (schema: object) => ajv.compile({ ...schema, components: spec.components });
  const variants = body.oneOf.map(compile);
  for (const [index, args] of [{}, { rows: ['row_demo'] }, { aggregate: [{ name: 'n', op: 'count' }] }].entries()) {
    expect(variants.map(check => check(args))).toEqual(variants.map((_, pos) => index === pos));
  }
  const valid = compile(body);
  for (const args of [{ rows: [], aggregate: [] }, { fields: null }, { filter: { field: 'Status', op: 'is' } }, { rows: [{ title: 'X' }] }, { rows: [{ key: { Customer: 'X' } }] }, { expand: [{ field: 'Contacts', fields: true }] }]) {
    expect(valid(args)).toBe(false);
  }
});
