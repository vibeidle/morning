import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'
import test from 'node:test'

// Capture the public Scalar configuration; exercise its real callback without a browser or vendor changes.
const source = await readFile(new URL('./scalar-reference.js', import.meta.url), 'utf8')
const { mount } = await import(`data:text/javascript;base64,${Buffer.from(source).toString('base64')}`)
let config
globalThis.Scalar = { createApiReference: (_selector, options) => { config = options } }
mount('#reference', '/docs/openapi.json')

test('operations follow list, create, detail, update, delete, action order', () => {
  const expected = [
    { method: 'get', path: '/api/v1/projects/{projectID}/topics' },
    { method: 'post', path: '/api/v1/topics' },
    { method: 'get', path: '/api/v1/topics/{topicID}' },
    { method: 'put', path: '/api/v1/topics/{topicID}' },
    { method: 'delete', path: '/api/v1/topics/{topicID}' },
    { method: 'post', path: '/api/v1/topics/{topicID}/merge' },
  ]
  assert.deepEqual([...expected].reverse().sort(config.operationsSorter), expected)
})

test('collection and action order also applies to standalone Channel APIs', () => {
  const expected = [
    { method: 'get', path: '/contacts' },
    { method: 'get', path: '/groups/{groupID}/members' },
    { method: 'post', path: '/contacts' },
    { method: 'get', path: '/contacts/{contactID}' },
    { method: 'put', path: '/contacts/{contactID}' },
    { method: 'delete', path: '/contacts/{contactID}' },
    { method: 'post', path: '/contacts/{contactID}/refresh' },
  ]
  assert.deepEqual([...expected].reverse().sort(config.operationsSorter), expected)
  assert.equal(config.tagsSorter, undefined, 'preserve OpenAPI tag order')
  assert.equal(config.url, '/docs/openapi.json')
  assert.equal(config.hideOpenInAiLinks, true, 'hide third-party AI links in offline docs')
})
