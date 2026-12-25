import { readFileSync } from 'node:fs';
import { resolve } from 'node:path';
import { waitFor } from '@testing-library/react';
import { expect, test, vi } from 'vitest';

test('the published Todo view guards only the changed cell and reports a failed receipt', async () => {
  document.body.innerHTML = '<button id="refresh"></button><p id="notice"></p><section id="items"></section>';
  const source = 'morning://channels/ch_fixture/sessions/room/messages/one';
  const openMessage = vi.fn().mockResolvedValue(undefined);
  const call = vi.fn(async (name: string, _input: unknown) => {
    if (name === 'status_field') return { fields: [{ id: 'field_status', config: { options: [{ id: 'opt_open', name: 'open' }, { id: 'opt_done', name: 'done' }] } }] };
    if (name === 'list_items') return { fields: [{ id: 'field_task', name: 'Task', kind: 'text' }, { id: 'field_status', name: 'Status', kind: 'select' }, { id: 'field_source', name: 'Source message', kind: 'message' }], items: [{ rowID: 'row_one', values: { Task: 'First', Status: 'opt_open', 'Source message': source } }] };
    if (name === 'save_item') return { status: 'failed', committed: false };
    throw new Error(`Unexpected operation: ${name}`);
  });
  vi.stubGlobal('morning', { call, openMessage });
  try {
    window.eval(readFileSync(resolve('../internal/morning/testdata/local-todo/view.js'), 'utf8'));
    await waitFor(() => expect(document.querySelector('input')?.value).toBe('First'));
    document.querySelector<HTMLButtonElement>('.source')!.click();
    expect(openMessage).toHaveBeenCalledWith(source);
    document.querySelector('select')!.value = 'done';
    document.querySelector<HTMLButtonElement>('article button:not(.source)')!.click();
    await waitFor(() => expect(document.querySelector('#notice')?.textContent).toContain('Not saved'));
    expect(call).toHaveBeenCalledWith('save_item', {
      table: '/Plugins/local-todo/items.data', requestID: expect.stringMatching(/^[0-9a-f-]{14}7/),
      updates: [{ row: 'row_one', set: { field_status: 'opt_done' }, expect: { field_status: 'opt_open' } }],
    });
  } finally {
    vi.unstubAllGlobals();
    document.body.replaceChildren();
  }
});
