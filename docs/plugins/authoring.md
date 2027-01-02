# morning Plugin Authoring Guide

A **morning plugin** is a self-contained directory centered on a strictly validated `plugin.json` manifest. Plugins extend morning across six orthogonal contribution surfaces—`tools`, `skills`, `hooks`, `automation`, `templates`, and `ui`—under an explicit atomic permission model.

> For packaging, Release Manifest v1, and distribution workflows, see [Publishing Plugins](publishing.md).
> For pairing a morning Admin Plugin with a standalone Channel Engine binary (`morning-plugin-<platform>`), see [Engine-Backed Channel Plugins](channel-engine-guide.md) and the live reference template [`vibeidle/morning-plugin-telegram`](https://github.com/vibeidle/morning-plugin-telegram).

## Brand & Naming

- **Always lowercase `morning`**: The product brand name is always written in all lowercase as `morning`, even at the start of a sentence or in titles and headings (for example, `morning plugins`, `morning Desktop`, `Connect Telegram to morning`). **Never** capitalize it as `Morning` in plugin `title`/`titles`, `description`/`descriptions`, `README.md`, `CHANGELOG.md`, or UI copy.
- **Allowed exceptions**: Only proper code, environment variable, HTTP header, or component identifiers may use different casing (for example, `MorningKit`, `MORNING_HOME`, `MORNING_PLUGIN_DATA_DIR`, `X-Morning-View-Scope`).

## 1. Manifest Contract (`plugin.json`)

morning decodes `plugin.json` strictly (`RejectUnknownMembers` / `additionalProperties: false`). Unknown or removed legacy fields are rejected at validation and install time.

### Top-Level Fields

| Field | Required | Type / Format | Notes |
| --- | --- | --- | --- |
| `name` | Yes | Lowercase package name (`1..64` chars) | Single-segment identifier (`^[a-z][a-z0-9_-]{0,63}$`); cannot use reserved namespaces (`channel`, `catalog`, `jobs`, `settings`, `plugin-settings`, host tool namespaces, or built-in domains). For community plugins, prefer `<author>-<name>` (for example `acme-weather`) to minimize name collisions—cross-source installs with an already-installed name are blocked with `409 plugin.source_conflict`. |
| `description` | Yes | Non-empty UTF-8 string | Default (English) description shown in management lists, previews, and search documents. |
| `descriptions` | No | `Record<string, string>` (max 32 locales, `1..2048` chars each, no NUL bytes) | Optional localized descriptions keyed by BCP 47 locale tag (for example `{"zh-Hans": "..."}`). **Because `plugin.json` rejects unknown fields, plugins using top-level `titles` or `descriptions` must raise `engines.morning` to at least `>=0.0.4`** so older morning hosts show a clear upgrade message instead of a schema error. |
| `version` | Local: No<br>Remote / `pack`: Yes | SemVer (`MAJOR.MINOR.PATCH[-pre][+build]`) | Optional for local directories under `$MORNING_HOME/plugins/` and `dev` mounts; non-empty values must be valid SemVer. Required when resolving remote sources or running `morning plugin pack`. |
| `title` | No | String | Default (English) display label; falls back to `name`. |
| `titles` | No | `Record<string, string>` (max 32 locales, `1..2048` chars each, no NUL bytes) | Optional localized display titles keyed by BCP 47 locale tag (for example `{"zh-Hans": "..."}`). **Requires raising `engines.morning` (e.g. `>=0.0.4`)** whenever declared. |
| `icon` | No | Lucide name or single-path SVG object | Either a lowercase Lucide name (`^[a-z0-9][a-z0-9-]{0,48}$`) or `{"path":"...","viewBox":"0 0 24 24","mode":"stroke"\|"fill"}` (`path` ≤ 2048 bytes). |
| `author` | No | String | Author or organization name. |
| `homepage` | No | `http(s)://` URL | Must not contain userinfo (`user:pass@`). |
| `repository` | No | `http(s)://` URL | Must not contain userinfo. |
| `license` | No | SPDX string | For example `"MIT"` or `"AGPL-3.0-or-later"`. |
| `keywords` | No | `string[]` (max 10) | Non-empty discovery tags. |
| `engines` | No | `{ "morning": ">=MAJOR.MINOR.PATCH" }` | Minimum compatible morning release version. Checked before strict schema validation so newer manifest fields produce actionable upgrade guidance on older hosts. |
| `visibility` | No | `"admin"` \| `"all"` | Controls non-admin access (`"all"` includes all authenticated principals with channel or `libraryRead` access, excluding anonymous callers and instance links; see derivation rules below). |
| `docs` | No | `string[]` | Package-relative UTF-8 doc files. Root `README.md`, `CHANGELOG.md`, and up to 8 localized `README.<locale>.md` files (with ISO-639-1 primary language subtags) are automatically recognized even when omitted from `docs`. |
| `permissions` | No | `string[]` (default `[]`) | Atomic permissions from the 12-item table below (no duplicates). |
| `config` | No | JSON object | Default configuration values; validated against `configSchema` (ignoring top-level `required`). |
| `configSchema` | No | JSON Schema object | Drives the admin configuration form. Supports top-level `"writeOnly": true` secrets and semantic pickers (`"format": "morning-table"` / `"morning-channel"`). |
| `tools` / `skills` / `hooks` / `automation` / `templates` / `ui` | At least one | Contribution objects/arrays | Every plugin must declare at least one contribution. |

Bundle size limit: `32 MiB` total across `plugin.json` and all non-ignored package files. Symlinks and paths escaping the package root are forbidden.

### Internationalization (`titles`, `descriptions`, and `README.<locale>.md`)

- **English default & product-focused `README.md`**: Author `title`, `description`, `README.md`, and `CHANGELOG.md` in English by default so plugins degrade cleanly across all locales. Keep bundled `README.md` / `README.<locale>.md` short and end-user focused (~20 lines explaining what the plugin does, quick start, and required permissions for morning's plugin detail page)—do not dump developer build commands, env vars, or internal CLI/script details into the bundled README. Keep bundled `CHANGELOG.md` English-only.
- **Locale fallback chain**: morning matches locale keys case-insensitively with a unified fallback chain:
  - `zh-Hans` / `zh-CN` / `zh-SG` → `zh-Hans` → `zh-CN` → `zh` → default
  - `zh-Hant` / `zh-TW` / `zh-HK` → `zh-Hant` → `zh-TW` → `zh-HK` → `zh` → default
  - Other `<lang>-<region>` → exact tag → `<lang>` → default
- **Localized READMEs**: Add root-level `README.<locale>.md` files (for example `README.zh-CN.md`, `README.ja.md`). Only files matching `^README\.([a-z]{2}(?:-[a-z]{2,4})?)\.md$` whose primary language subtag is a valid ISO-639-1 code are recognized (non-locale files like `README.dev.md` or `README.old.md` are ignored for localization). Up to 8 localized READMEs are surfaced in install previews (`readmes`) and merged into a single logical **README** tab in the plugin Overview view that follows the active host locale.
- **`engines.morning` compatibility floor**: Whenever a manifest declares top-level `titles` or `descriptions`, set `"engines": { "morning": ">=0.0.4" }` (or higher) so older hosts report an explicit version mismatch before strict schema validation runs.

## 2. Permissions, Visibility, and Risk Level

### Atomic Permissions (12 Items)

All plugin backend execution (`tools`, `ui.server`, `hooks`, and `automation.rules`) enters through a unified permission guard. Permission denials return a structured `Deny` error so JavaScript callers can `try`/`catch` and Agents can recover without crashing the run.

| Permission | Covered Tool Domains / Host Capabilities | Implies | Notes |
| --- | --- | --- | --- |
| `library.read` | Read-only `doc.*`, `table.*`, `file.*` | Own `templates` tables are always readable | Subject to caller principal and workspace scope. |
| `library.write` | Write `doc.*`, `table.*` (`table.create`, batch/view/field edits), `file.*` | `library.read`; own `templates` tables are writable in writable slots | Requires admin principal and a writable slot. |
| `channels.read` | Read-only `channel.*`, `message.*`, `inbox.*`, read-only Channel extension tools | — | Required for `message`-triggered rules and reading Channel events. |
| `channels.write` | Write `channel.*`, `message.*`, `outbox.*`, write Channel extension tools, `POST /channels/:id/messages` | `channels.read` | Requires writable channel access and a writable slot. |
| `people.read` | Read-only `identity.*`, `directory.*`, `person.*` | — | Reading messages via `identity.messages`/`identity.content` also requires `channels.read`; table hits also require `library.read`. |
| `people.write` | Write `identity.*`, `person.*` | `people.read` | Requires admin principal. |
| `events.read` | `morning.events.list(...)` and non-message `event`-triggered rules | — | Channel-scoped events also require `channels.read`. |
| `events.write` | `morning.events.emit(name, data)` | `events.read` | Emits `plugin.<pkg>.<name>` only. |
| `notify` | `morning.notify.send(input)` | — | Rate-limited (10/min), 5m dedup under `custom:plugin.<pkg>:` namespace, forbidden inside hooks. |
| `net` | `morning.http.fetch(url, options?)` | — | Available only inside plugin code, never in ad-hoc `execute` scripts. |
| `llm` | `morning.llm.generate`, `morning.agent.run`, `bot.ask`, `analyze.*`, plugin `kind: "agent"` rules | — | Admin only (`analyze.*` also requires `channels.read`, and `library.write` when writing tables). |
| `exec` | `morning.exec.{start,wait,kill,list,startService,stopService,listServices}` | — | Admin only; capability approval pins the full package `execBundleDigest`. |

- **No declaration required**: `search`, `call`, `execute`, `table.outputSchema`, `text.*`, `schema.*`, `morning.kv.*` (package-private KV), `morning.views.post`, `run.start`, and calling tools declared by the same package.
- **Never open to plugins**: management domains such as `apikey`, `system`, `remote`, `webhook`, `storage`, `plugin`, `model`, `bot` (management writes), and `automation` (management writes).
- **Cross-plugin calls**: When plugin A calls a tool in plugin B, runtime switches to B's package identity, templates, and KV namespace while intersecting permissions (`A ∩ B`) and writability.
- **Hook isolation**: Host-dispatched hooks clear any outer plugin's guard and scope before mounting the hook plugin's own permissions, preventing an outer plugin from breaking another plugin's `tool.before` hook.

### Visibility & Risk Level Derivation

- **Default `visibility`**: If the manifest declares any `permissions` or any backend capability (`tools`, `hooks`, `ui.server`, `automation`, or a page with `replaces`), the default is `"admin"`. Otherwise it defaults to `"all"`. `"all"` grants access to all authenticated principals with channel or `libraryRead` access (excluding anonymous callers and instance links). Setting `"visibility": "all"` on a plugin with permissions or backend capabilities requires explicit administrator approval; host `visibilityOverride` can only tighten `"all"` to `"admin"`.
- **Read-only `riskLevel`** (highest match wins):
  1. `elevated`: declares `exec` permission or any `ui.pages[].replaces`.
  2. `standard`: declares any other `permissions` or any backend capability (`tools`, `hooks`, `ui.server`, `automation`).
  3. `sandboxed`: frontend HTML/TS/TSX UI (`ui.pages[].entry`, `ui.panels`, or `ui.actions`) with no permissions or backend capabilities.
  4. `declarative`: pure `skills`, `docs`, `templates`, or `board`-only pages.

## 3. Orthogonal Contributions

### 3.1 `tools`

External callable tools registered as `<package>.<toolName>`. Each tool points to a package-relative `.js` or `.ts` file with a **`default` export function**.

- Required fields: `script`, `inputSchema` (JSON Schema object or boolean).
- Optional fields: `description`, `outputSchema` (omit to skip output schema validation), `readOnly` (default `false`), `agentVisible` (default `true`; when `false`, hidden from Agent `search`/`call` while remaining callable by Automations, `run.start`, same-package scripts, and admin `POST /api/v1/call`), `coalesce` (`"latest"` | `"none"`), `parameters` (map of parameter name to `"file"` | `"table"` | `"outputDir"`), `chatEntry` (one-line prompt entry, only when `agentVisible` is true), `outputKind` (`"value"` | `"run"` | `"report"` | `"table"`), `partialStatus` (requires an object `outputSchema` whose `status` property accepts `"partial"`), `recoverWriteReceipt`, `redactInput`.

### 3.2 `skills`

Markdown instructions registered as `/<package>.<skillID>`. Each entry declares `id`, `name`, optional `description`, and a `.md` `file` (non-empty UTF-8, ≤ `256 KiB`, max 64 skills per package). A **skill-only plugin needs only 2 files**: `plugin.json` and one `.md` file.

### 3.3 `hooks`

Supported hook points:

- `agent.prepare`: `{ script, order?, timeoutMs? }`
- `tool.before`: `{ script, onError: "allow"|"deny", tools?, order?, timeoutMs? }`
- `tool.after`: `{ script, tools?, order?, timeoutMs? }`
- `message.before_send`: `{ script, onError: "allow"|"deny", order?, timeoutMs? }`

Hook scripts export a `default` function. Default `timeoutMs` is `1000` (1 second).

### 3.4 `automation` (`bots` and `rules`)

Mirrors morning's Automations module 1:1:

- `bots[]`: `{ key, name, description?, avatar?, soul? }`
  - `soul` points to a package-relative `.md` file (≤ `32 KiB`, may reference `/<pkg>.<skillID>`). Synced read-only into `bots.soul`; plugins never declare `model`—users assign and keep their own model override in **Automations → Bots** across upgrades and rollbacks.
- `rules[]`: `{ key, name, bot?, trigger, cron?, intervalSeconds?, events?, sessionRules?, messageFilters?, debounceSeconds?, recentMessages?, permissionMode?, coalesce?, action }`
  - `trigger`: `"manual"` | `"cron"` (5-field) | `"interval"` | `"message"` (requires `channels.read`) | `"event"` (requires `events.read`; non-`plugin.*` events also require `channels.read`).
  - `messageFilters`: optional array (up to 20 groups; OR across items, AND within each item; empty array or legacy `[{}]` matches all messages). Each item supports Stage 1 metadata fields (`mentionSelf?: boolean`, `directOnly?: boolean`) and Stage 2 zero-LLM content fields (`contains?: string[]` up to 20×128 chars, case-insensitive substring; `prefixes?: string[]` and `ignorePrefixes?: string[]` up to 10×64 chars each, leading-space trimmed, trailing space preserved for word boundaries such as `"/ask "`, longest matched prefix by lowercased character count is exposed as `matchedPrefix` on the message input; `matchedPrefix` is the configured prefix string and message bodies may contain leading whitespace or differing case, so scripts must not slice content directly by `matchedPrefix` byte length). Blank terms inside string arrays are rejected. Backward-compatible additive extension of Manifest v1.
  - `action.kind`:
    - `"tool"`: `{ kind: "tool", tool: "<shortToolName>", input?: { ... } }`. `input` supports symbolic references `{"$template": "items.data"}` and `{"$config": "key"}` (non-`writeOnly` keys only).
    - `"script"`: `{ kind: "script", script: "rules/run.js" }`. Package-relative `.js`/`.ts` file exporting a `default` function (no inline code).
    - `"agent"`: `{ kind: "agent", prompt: "...", reasoning?, maxSteps? }`. Requires `llm` permission; non-secret projected config is appended automatically as `[plugin config]`.
  - `recentMessages` is allowed only on `kind: "agent"` rules.
  - `coalesce` (`"latest"` | `"none"`): resolves as `rule.coalesce` → `tool.coalesce` → default (channel-less events default to `"none"`).

### 3.5 `templates`

Package-relative `.data` table schema JSON files initialized automatically under `/Plugins/<name>/` on enable/approval. A plugin can always read its own template tables and write them in writable slots.

### 3.6 `ui` (`pages`, `panels`, `actions`, `server`)

- `pages[]`: Standalone views at `/plugins/<pkg>/<id>`. Declare exactly one of `entry` (`.html`/`.ts`/`.tsx`) or `board` (`.json`), plus `id`, `title`, optional `titles`, `icon`, `assets`, `keepAlive`, `replaces` (`channel:<type>`, `entities`, or `library`), and `reference` (JSON Schema).
- `panels[]`: Embedded views with `id`, `slot`, `entry`, `title`, optional `titles`, `icon`, `assets`, `channelTypes`, `keepAlive`. Allowed `slot` values:
  - `channel.aside`, `entity.detail`, `table.view`, `dashboard.widget`, `record.detail`.
- `actions[]`: Host menu/header actions with `id`, `placement`, `title`, optional `titles`, `icon`, `channelTypes`, and exactly one of `open` (a declared page or panel ID) or `run` (a `ui.server` handler name).
  - Channel placements (`session.menu`, `message.menu`) support **`open` only**. (`channel.header` is **deprecated**: still accepted by Manifest v1 validation for backward compatibility, but no longer rendered by the host UI.)
  - Database placements (`table.toolbar`, `row.menu`, `record.header`) support **`open` or `run`**.
- `server`: Private UI backend module invoked from browser views via `window.morning.call(handlerName, args)` (`POST /api/v1/views/plugin/<pkg>/call`). Never enters the global Tools catalog.
  - String shorthand (`"ui/server.ts"`) or object (`{ "entry": "ui/server.ts", "handlers": { ... } }`).
  - Must export at least one **named function** (`export function getStatus(...) {}` or hyphenated `export { fn as "channel-prepare" }`).
  - **`export *` is forbidden**, and `"default"` is not callable as a handler.
  - Optional `handlers.<name>` metadata: `description`, `readOnly`, `viewerCallable` (explicitly allows non-admin viewers on `all`-visible plugins), `inputSchema`, `outputSchema`, `redactInput`.

## 4. Validatable Examples

All JSON manifests below pass strict schema validation and `morning plugin validate --offline` once their referenced files exist in the package directory.

### Example A: Minimal 2-File Skill-Only Package (No `version` Needed Locally)

Directory layout:

```text
triage-skill/
├── plugin.json
└── skills/triage.md
```

`plugin.json`:

```json
{
  "name": "triage-skill",
  "title": "Triage Skill",
  "description": "Reusable Markdown checklist for triaging incoming customer threads.",
  "skills": [
    {
      "id": "triage",
      "name": "Thread Triage Checklist",
      "description": "Classify urgency, owner, and required follow-up.",
      "file": "skills/triage.md"
    }
  ]
}
```

### Example B: Tool + `ui.server` (Named & Hyphenated Exports, No `export *`)

Directory layout:

```text
ops-console/
├── plugin.json
├── README.md
├── tools/ping.ts
└── ui/
    ├── index.html
    └── server.ts
```

`plugin.json`:

```json
{
  "name": "ops-console",
  "version": "0.1.0",
  "title": "Ops Console",
  "description": "Inspect service health via an agent tool and a private UI backend.",
  "icon": "activity",
  "visibility": "all",
  "permissions": ["net", "events.write"],
  "configSchema": {
    "type": "object",
    "additionalProperties": false,
    "properties": {
      "endpoint": { "type": "string", "title": "Health Endpoint" },
      "apiToken": { "type": "string", "title": "API Token", "writeOnly": true }
    }
  },
  "tools": {
    "ping": {
      "description": "Check the configured health endpoint and emit an event on failure.",
      "script": "tools/ping.ts",
      "readOnly": false,
      "inputSchema": {
        "type": "object",
        "additionalProperties": false,
        "properties": {
          "timeoutMs": { "type": "integer", "minimum": 100, "maximum": 10000 }
        }
      },
      "outputSchema": {
        "type": "object",
        "required": ["ok", "status"],
        "properties": {
          "ok": { "type": "boolean" },
          "status": { "type": "integer" }
        }
      }
    }
  },
  "ui": {
    "pages": [
      {
        "id": "main",
        "title": "Ops Console",
        "entry": "ui/index.html",
        "icon": "activity",
        "keepAlive": true
      }
    ],
    "server": {
      "entry": "ui/server.ts",
      "handlers": {
        "getStatus": {
          "description": "Read cached health status for the page.",
          "readOnly": true,
          "viewerCallable": true
        },
        "channel-prepare": {
          "description": "Run a hyphenated admin action.",
          "readOnly": false
        }
      }
    }
  }
}
```

`ui/server.ts` (explicit named exports; never use `export *`):

```ts
export function getStatus() {
  return morning.kv.get("last-status") ?? { ok: false, status: 0 };
}

function prepareChannel(input: { id: string }) {
  morning.kv.set("prepared", input.id);
  return { ok: true, id: input.id };
}

export { prepareChannel as "channel-prepare" };
```

### Example C: `automation: { bots, rules }` (Bot + `agent`, `script`, and `tool` Rules)

`plugin.json`:

```json
{
  "name": "daily-chat-analyst",
  "version": "0.1.0",
  "title": "Daily Chat Analyst",
  "description": "Summarize daily conversations into a Library table with a dedicated Bot.",
  "permissions": ["channels.read", "library.write", "events.write", "llm"],
  "configSchema": {
    "type": "object",
    "additionalProperties": false,
    "properties": {
      "watchChannel": {
        "type": "string",
        "title": "Channel",
        "format": "morning-channel"
      }
    }
  },
  "templates": ["templates/digest.data"],
  "tools": {
    "record_digest": {
      "description": "Write a digest summary row into the plugin table.",
      "script": "tools/record-digest.js",
      "inputSchema": {
        "type": "object",
        "required": ["table"],
        "properties": {
          "table": { "type": "string" }
        }
      }
    }
  },
  "automation": {
    "bots": [
      {
        "key": "analyst",
        "name": "Chat Analyst",
        "description": "Summarizes channel activity into concise daily briefs.",
        "soul": "bots/analyst.md"
      }
    ],
    "rules": [
      {
        "key": "daily_summary",
        "name": "Daily Channel Summary",
        "bot": "analyst",
        "trigger": "cron",
        "cron": "0 9 * * *",
        "recentMessages": 50,
        "permissionMode": "standard",
        "action": {
          "kind": "agent",
          "prompt": "Review recent messages and write a concise brief."
        }
      },
      {
        "key": "sync_digest",
        "name": "Sync Digest Row",
        "trigger": "manual",
        "permissionMode": "standard",
        "action": {
          "kind": "tool",
          "tool": "record_digest",
          "input": {
            "table": { "$template": "templates/digest.data" }
          }
        }
      },
      {
        "key": "on_message_tag",
        "name": "Tag Incoming Messages",
        "trigger": "message",
        "sessionRules": [
          { "channelID": { "$config": "watchChannel" } }
        ],
        "permissionMode": "standard",
        "action": {
          "kind": "script",
          "script": "rules/on-message.js"
        }
      }
    ]
  }
}
```

### Example D: Channel Sidebar Panel (`channel.aside`) + Message Menu Action (`message.menu`)

`plugin.json`:

```json
{
  "name": "thread-inspector",
  "version": "0.1.0",
  "title": "Thread Inspector",
  "description": "Inspect thread context in the channel sidebar and jump from any message menu.",
  "permissions": ["channels.read"],
  "visibility": "all",
  "ui": {
    "panels": [
      {
        "id": "inspector",
        "slot": "channel.aside",
        "title": "Inspector",
        "entry": "ui/panel.html",
        "icon": "panel-right",
        "channelTypes": ["slack", "telegram"],
        "keepAlive": true
      }
    ],
    "actions": [
      {
        "id": "inspect-message",
        "placement": "message.menu",
        "title": "Inspect Message",
        "icon": "search",
        "channelTypes": ["slack", "telegram"],
        "open": "inspector"
      }
    ]
  }
}
```

## 5. Backend Runtime Primitives

These host primitives are exposed on global `morning.*` **only inside installed or built-in plugin code** (`tools`, `ui.server`, `hooks`, and plugin `script` rules; `morning.notify.send` is additionally available in administrator-owned automation scripts). Ad-hoc `execute` scripts receive a permission denial.

### 5.1 `morning.http.fetch(url, options?)`

- **Permission**: `net` (mutating methods also require a writable context; `GET` and `HEAD` are marked read-only).
- **Signature**:

  ```ts
  const res = morning.http.fetch(url, {
    method?: "GET" | "POST" | "PUT" | "PATCH" | "DELETE" | "HEAD", // default "GET"
    headers?: Record<string, string>,
    body?: string,                                                  // forbidden on GET/HEAD; max 512 KiB
    timeoutMs?: number,                                             // default 30000, max 60000 (hooks default 1000ms)
  });
  ```

- **Return shape**:

  ```json
  {
    "ok": true,
    "status": 200,
    "headers": { "content-type": "application/json" },
    "body": "{\"healthy\":true}"
  }
  ```

  - HTTP 4xx/5xx responses return normally with `ok: false`, actual `status`, lowercased `headers`, and `body`.
  - Network failures return `{ ok: false, status: 0, headers: {}, body: "", error: { code, message } }` without crashing the script or marking a write as committed.
  - Error codes: `response_too_large` (response > `1 MiB`), `timeout`, `dns_error`, `too_many_redirects` (follows up to `5` redirects; cross-host redirects strip `Authorization`, `Proxy-Authorization`, and `Cookie`), `invalid_redirect`, `network_error`.
- **Network & URL rules**: Only `http://` and `https://` without userinfo. Private/LAN addresses and standard environment proxy variables (`HTTP_PROXY`, `HTTPS_PROXY`, `NO_PROXY`) are supported.
- **Audit & redaction**: Script receipts and `GET /api/v1/plugins/:name/runtime` record method, URL, status, duration, response byte length, and response SHA-256—**never** response bodies or `Set-Cookie`. Request headers, request bodies, and any configured `writeOnly` secret values appearing in URLs or error messages are redacted (`[REDACTED]`).

### 5.2 `morning.kv.{get,list,set,patch,delete}`

- **Permission**: None required (strictly scoped to the owning plugin).
- **Scopes**:
  - Default `"shared"` (`plugin:<pkg>:shared`): shared with `window.morning.kv` in plugin UI views and automatically publishes `view.kv_changed`.
  - Optional `{ scope: "user" }` (`plugin:<pkg>:u:<viewerKey>`): available only inside `ui.server` handlers. Non-admin callers invoking a `viewerCallable: true` handler may read `"shared"` and write their own `"user"` scope, but cannot write `"shared"`.
- **Operations**:
  - `morning.kv.get(key, { scope? })` → `{ key, value, revision, updatedAt }` or `null` when absent (never throws `NotFound`).
  - `morning.kv.list({ prefix?, limit?, cursor?, scope? })` → `{ items: [...], nextCursor?, truncated }`.
  - `morning.kv.set(key, value, expectedRevision | { expectedRevision?, scope? })`:
    - Omitting `expectedRevision` performs an **unconditional overwrite** (`{ ok: true, key, value, revision, updatedAt }`).
    - Passing `expectedRevision` checks optimistic concurrency and returns `{ ok: false, current }` on conflict without crashing the script.
  - `morning.kv.patch(ops, { scope? })`: batch operations `[{ op?: "set"|"delete", key, value?, expectedRevision? }]` → `{ items: [{ key, ok, version?, conflict?, current?, error? }] }`.
  - `morning.kv.delete(key, expectedRevision | { expectedRevision?, scope? })` → `{ ok: true, deleted, key?, revision? }` or `{ ok: false, current }` on conflict.
- **Isolation & cleanup**: Cross-plugin calls isolate KV to the callee package. Uninstalling `foo` deletes only `plugin:foo` and `plugin:foo:*` scopes, never touching `plugin:foo-bar:*`.

### 5.3 `morning.events.{emit,list}`

- **`morning.events.emit(name, data?)`**:
  - **Permission**: `events.write` (and writable context).
  - `name` must match `^[a-z0-9][a-z0-9._-]{0,63}$`; host prefixes it to `plugin.<pkg>.<name>`.
  - `data` must be a valid JSON object ≤ `64 KiB` (defaults to `{}`).
  - Returns `{ ok: true, type, sequence, depth, time }`.
  - Persisted to `event_log`, wakes automation subscribers immediately, and broadcasts to live listeners/webhooks.
  - **Rate limit**: `60` emits per minute per package (both accepted emits and rejections are logged to plugin logs).
  - **4-layer cycle guard**: `eventDepth` starts at `0`, increments by `1` per emitted event, and propagates across event-triggered rules, `run.start` child runs, and continuations. When `eventDepth >= 3`, `events.emit` is rejected with `event_depth_exceeded` (blocking layer 4).
  - **Spoofing protection**: `plugin.*` is reserved; Channels and Links cannot emit or forge `plugin.*` events.
- **`morning.events.list(query?)`**:
  - **Permission**: `events.read` (reading Channel-scoped events additionally requires `channels.read` and caller channel access).
  - Query: `{ types?: string[], channelID?: string, afterSeq?: number, limit?: number }` (`limit` 1..200, default `50`).
  - Excludes `message.created` (use `message.*` tools for message bodies). Returns `{ items: [{ sequence, type, channelID?, sessionID?, data, depth, time }], nextAfterSeq?, hasMore }`.

### 5.4 `morning.exec.{startService,stopService,listServices}` (Managed Services)

- **Permission**: `exec` (admin only, non-built-in plugins only). `startService` and `stopService` are write operations forbidden in read-only tools/handlers, agent hooks, `read_only`/`standard` background runs, and dry-run trials; `listServices` is read-only and returns only the current package's services without echoing `env`.
- **Quota & idempotency**: Up to `8` managed services per package. Calling `startService({ name, argv, env?, cwd? })` with an existing semantic `name` (`^[a-z][a-z0-9_-]{0,63}$`) is a no-op if `argv`, `cwd`, `env`, and the package's approved digest are unchanged and the service is already active; otherwise the host gracefully stops the previous instance, resets crash counters, and starts the new specification. `stdin` and `allowBreakaway` are not accepted—managed services always stay inside the host supervision tree.
- **Host environment injection & orphan prevention (`MORNING_SERVICE_SUPERVISED=1` + stdin EOF)**:
  - Host layers inherited env, offline toolchain defaults (`UV_PYTHON_DOWNLOADS=never`, `NPM_CONFIG_IGNORE_SCRIPTS=true`), caller `env`, and host-owned overrides that caller `env` cannot replace:
    1. `MORNING_PLUGIN_DATA_DIR`: stable per-package data directory (`<MORNING_HOME>/data/plugins/<package>`).
    2. `MORNING_SERVICE_SUPERVISED=1`: signals that the process is supervised by morning.
    3. `MORNING_CHANNEL_ADDRESS`: active local Channel socket address when available (omitted when the socket is unavailable without blocking startup).
  - For every managed service attempt, the host attaches the read end of a dedicated `os.Pipe()` to `stdin` and holds the write end open without writing to it. On normal shutdown or stop, the default total stop budget on Unix is `5s`: the host closes the write end first and waits up to half the budget (`2.5s`) for a clean EOF exit, then sends `SIGTERM` and waits the remaining half (`2.5s`) before escalating to `SIGKILL` (on Windows, the host closes the write end and terminates the process tree via its Job Object). If morning crashes or is terminated with `SIGKILL`, the OS kernel immediately closes the write end. **Managed service executables should watch `stdin` for EOF when `MORNING_SERVICE_SUPERVISED=1` and exit cleanly**, releasing file locks and sockets so a restarted morning instance can bring up a fresh process immediately.
- **Supervision, backoff, and diagnostics**:
  - `phase` transitions to `"running"` as soon as the process spawns successfully.
  - On unexpected exit, if the process stayed up for `>= 1m`, the consecutive crash counter resets and backoff returns to `1s`; otherwise backoff doubles (`1s → 2s → 4s → 8s → 16s → 30s`) and trips to `"failed"` after `5` consecutive failures.
  - Bounded stderr (64 KiB ring) extracts the last structured JSON `{"code","message"}` line (or the truncated last non-empty line / exit code summary) into `failure` and records it under plugin logs (`source: "service"`).
- **Lifecycle & approval boundary**:
  - Normal morning shutdown stops managed service processes while preserving `desired_state = "running"` so services resume automatically on the next startup. Disabling a plugin sets `desired_state = "stopped"`; uninstalling removes all service records.
  - Approved upgrades, version switches, and `autoApprove` updates refresh `approved_digest` in the same transaction and automatically resume services with `desired_state = "running"`; failed updates that roll back restore previously running services. Unapproved on-disk changes stop running services and mark `digestMismatch: true` until an administrator approves the new digest.
  - **Security boundary**: `approved_digest` pins the plugin package bundle itself (`plugin.json` and package files). It does **not** hash or verify external standalone executables referenced by `argv`.

### 5.5 `morning.notify.send(input)`

- **Permission & caller scope**: Requires the `notify` permission (and a writable context) inside installed or built-in plugin code, or execution inside an administrator-owned automation script. **Forbidden** inside hooks (`agent.prepare`, `tool.before`, `tool.after`, `message.before_send`) and ad-hoc `execute` scripts.
- **Signature** (strict JSON object; unknown fields are rejected):

  ```ts
  const res = morning.notify.send({
    title: string,                                // required, sanitized & truncated to 120 runes
    summary?: string,                             // optional, sanitized & truncated to 300 runes
    dedupKey?: string,                            // optional key suffix for 5m deduplication
    link?: string,                                // optional relative in-app path starting with "/" (max 512 runes)
    severity?: "info" | "warning" | "error",      // optional
  });
  ```

- **Return shape**:

  ```json
  {
    "sent": true,
    "deduped": false,
    "dedupKey": "custom:plugin.my-plugin:sla-1",
    "dispatched": 1
  }
  ```

  - `deduped`, `dedupKey`, and `dispatched` are omitted when empty/zero/false. When deduplicated within the 5-minute window, returns `{ sent: false, deduped: true, dedupKey }`.
- **Rate limit, deduplication & dispatch**:
  - **Rate limit**: Up to `10` calls per minute per caller (`ErrResourceExhausted` when exceeded).
  - **Deduplication**: Explicit `dedupKey` values are scoped under `custom:plugin.<pkg>:` (or `custom:automation.<id>:` for admin automation scripts) and deduplicated for `5` minutes.
  - **Dispatch**: Publishes a `system.custom_notification` event and delivers to configured Desktop app and IM consumers that have **Plugins & scripts** (`custom`) enabled, as well as any Webhook subscribed to `system.custom_notification`. Does not create operational alert rows.

## 6. Local Development, Auto-Management, and Detach/Fork Boundaries

### CLI Workflow

```sh
# 1. Scaffold a new plugin offline (templates: page, channel-aside, hook, full)
morning plugin create my-plugin --template full

# 2. Generate TypeScript bridge declarations & optional client/harness
morning plugin types ./my-plugin/morning.d.ts

# 3. Validate manifest, backend bundling, templates, and UI bundling offline
morning plugin validate --offline ./my-plugin
morning plugin inspect --offline ./my-plugin

# 4. Mount in dev mode (or watch for hot reload)
morning plugin dev ./my-plugin
morning plugin dev ./my-plugin --watch

# 5. Invoke a declared tool or a private ui.server handler directly
morning plugin dev call my-plugin ping --data '{"timeoutMs":3000}'
morning plugin dev call my-plugin getStatus --ui --data '{}'

# 6. Inspect runtime logs or capture a headless read-only screenshot
#    (shot enforces X-Morning-View-Scope: write=0 on the backend)
morning plugin logs my-plugin --limit 100
morning plugin shot my-plugin --page main --theme dark --out preview.png
```

### Automatic Management under `$MORNING_HOME/plugins/`

morning automatically discovers every direct subdirectory under `$MORNING_HOME/plugins/` containing a regular `plugin.json`:

- Host-managed directories under `$MORNING_HOME/plugins/<name>/` store a dot-prefixed provenance file `.morning-meta.json` (mode `0600`, ignored by `bundleDigest`, `export`, `fork`, `/files`, and local `.git/info/exclude`). External `dev` directories are never modified.
- When rebuilding from an empty database (stop the server before copying plugin directories), morning verifies `.morning-meta.json` (`schemaVersion`, package name match, `bundleDigest`, source grammar, and absence of a root `.git` entry): intact `installed` snapshots restore `origin: "installed"` and `source` provenance, forked `local` packages restore `forkedFrom`, and missing, tampered, or `.git`-backed directories safely register as `origin: "local"`.
- Newly discovered or recovered plugins are always registered with `enabled: false` and `approvedBy: ""`—disk code is never executed silently and capabilities still require administrator approval.
- Invalid or syntactically broken `plugin.json` directories are still registered with a live `loadError` so administrators can inspect files, fix them on disk (metadata refreshes automatically without restarting), or uninstall them.
- There is no unmanaged/adopt workflow: uninstalling a managed plugin (`local` or `installed`) removes its database state and deletes `$MORNING_HOME/plugins/<name>` (use Disable to keep files). Uninstalling a `dev` mount only removes the registration and watcher without deleting your external working directory.

### Read-Only Body vs. User Layer & Detach/Fork Escape Hatches

- **Read-only plugin body**: Plugin code, `skills` text, `bots[].soul`, and `rules[]` definitions are owned by the package and update cleanly without merge conflicts.
- **Preserved user layer**: Per-resource `enabled` toggles (separate from lifecycle `suspended`), `bot.model` assignments, and plugin `config` (including `writeOnly` secrets and unknown keys across rollbacks) are preserved across upgrades and rollbacks.
- **Escape hatches** (each Detach atomically copies into user-owned state and disables the plugin original to prevent duplicate triggers or duplicate Agent skills):
  - **Bot + bound rules group**: `POST /api/v1/bots/:botID/detach` copies the Bot (`/bots/<newSlug>/SOUL`) and all bound rules, rebinds them, and disables the original plugin Bot. Returns `409 Conflict` if the group includes any `script` rule (use Fork instead).
  - **Standalone rule**: `POST /api/v1/automations/:automationID/detach` copies a standalone `agent` or `tool` rule and disables the original. Returns `409 Conflict` for rules bound to a plugin Bot (detach the Bot group) or `script` rules (use Fork).
  - **Skill**: `POST /api/v1/skills/:id/detach` creates a user-owned Skill copy and disables the plugin Skill via overlay (works even while the owning plugin is disabled).
  - **Full package customization**: `POST /api/v1/plugins/:name/fork` creates an editable local fork of any `installed`, `dev`, or `builtin` plugin.
