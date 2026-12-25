package plugin

import "github.com/vibeidle/morning/internal/morning/model"

const morningViewSkillName = "morning View Development Guide"

const morningViewSkillDescription = "On-demand reference for building live morning plugin pages, panels, and ui.server backends using the v6 manifest (permissions, tools, ui.server), window.morning SDK, morning-kit components & charts, theme CSS variables, and configSchema."

const morningViewSkillContent = `# morning View Development Guide

Build live, interactive morning plugin views, panels, and private ` + "`ui.server`" + ` backends with zero external CDN dependencies.

## 1. v6 Manifest Model (` + "`permissions`" + `, ` + "`visibility`" + `, Orthogonal Contributions)
morning plugins use a flat v6 ` + "`plugin.json`" + ` manifest with **no** legacy ` + "`execution`" + `, ` + "`functions`" + `, ` + "`surfaces`" + `, or top-level ` + "`exec`" + ` fields:
- **Atomic ` + "`permissions`" + `** (declare only what is needed): ` + "`library.read`" + `, ` + "`library.write`" + `, ` + "`channels.read`" + `, ` + "`channels.write`" + `, ` + "`people.read`" + `, ` + "`people.write`" + `, ` + "`events.read`" + `, ` + "`events.write`" + `, ` + "`net`" + `, ` + "`llm`" + `, ` + "`exec`" + `.
- **Derived ` + "`visibility`" + ` & ` + "`riskLevel`" + `**:
  - Pure UI / board pages with no ` + "`permissions`" + ` default to ` + "`visibility: \"workspace\"`" + ` (` + "`riskLevel: \"declarative\"`" + ` or ` + "`\"sandboxed\"`" + `).
  - Adding ` + "`permissions`" + `, ` + "`tools`" + `, ` + "`hooks`" + `, ` + "`automation`" + `, or ` + "`ui.server`" + ` defaults to ` + "`visibility: \"admin\"`" + ` (set ` + "`\"visibility\": \"workspace\"`" + ` explicitly if non-admin workspace viewers should also access the view after admin approval).
- **Orthogonal contributions**: ` + "`tools`" + ` (default export per script, ` + "`outputSchema`" + ` optional, ` + "`readOnly`" + ` defaults ` + "`false`" + `, ` + "`agentVisible`" + ` defaults ` + "`true`" + `), ` + "`skills`" + `, ` + "`hooks`" + `, ` + "`automation: { bots, rules }`" + ` (` + "`action.kind`" + ` is ` + "`\"tool\"`" + ` with ` + "`tool`" + `, ` + "`\"script\"`" + ` with ` + "`script`" + `, or ` + "`\"agent\"`" + ` with ` + "`prompt`" + `), ` + "`templates`" + `, and ` + "`ui: { pages, panels, actions, server }`" + `.
- **Icons**: any valid lowercase Lucide icon name matching ` + "`^[a-z0-9][a-z0-9-]{0,48}$`" + ` (e.g. ` + "`bar-chart-3`" + `, ` + "`trending-up`" + `, ` + "`table`" + `, ` + "`sparkles`" + `) or a single-path SVG object ` + "`{\"path\":\"...\",\"viewBox\":\"0 0 24 24\",\"mode\":\"stroke\"}`" + `.
- **Live Data Paradigm**: ALWAYS query live Library tables and Channels through ` + "`window.morning`" + ` SDK primitives (` + "`morning.table`" + `, ` + "`morning.api`" + `, ` + "`morning.call`" + `) rather than baking static JSON snapshots into HTML.

Example v6 ` + "`plugin.json`" + ` (UI page + ` + "`ui.server`" + ` + Library read):
` + "```json" + `
{
  "name": "metrics-view",
  "title": "Metrics View",
  "description": "Live metrics view backed by Library tables and a ui.server handler",
  "permissions": ["library.read"],
  "visibility": "workspace",
  "ui": {
    "pages": [
      { "id": "main", "title": "Metrics", "entry": "index.html", "icon": "bar-chart-3" }
    ],
    "server": {
      "entry": "server.js",
      "handlers": {
        "getStatus": { "readOnly": true, "viewerCallable": true }
      }
    }
  }
}
` + "```" + `

## 2. Real ` + "`window.morning`" + ` Bridge SDK (` + "`MorningViewBridge`" + `)
` + "`window.morning`" + ` is injected synchronously before module scripts run. Check ` + "`morning.has(capability)`" + ` and subscribe via ` + "`morning.onContext(fn)`" + ` / ` + "`morning.onTheme(fn)`" + `:
- **Tables (` + "`morning.table`" + ` — available when ` + "`library.read`" + ` is approved, on own ` + "`templates`" + ` tables, or in table slots)**:
  - ` + "`await morning.table.getSchema(tableID?)`" + `
  - ` + "`await morning.table.queryWindow({ limit: 200 }, tableID?)`" + `
  - ` + "`await morning.table.queryStats(query, tableID?)`" + `
  - ` + "`await morning.table.mutateRows(payload, tableID?)`" + ` (requires ` + "`library.write`" + ` or own template table on a writable slot)
  - ` + "`await morning.table.openRecord(rowID, tableID?)`" + `
- **Channel API (` + "`morning.api`" + ` — requires ` + "`channels.read`" + ` / ` + "`channels.write`" + `)**:
  - ` + "`const { data } = await morning.api.get('/sessions', { channelID, query: { limit: 50 } })`" + `
  - ` + "`const { data } = await morning.api.get('/sessions/{sessionID}/messages', { channelID, path: { sessionID } })`" + `
  - ` + "`await morning.api.post('/messages', { channelID, body: { sessionID, contents: [{ type: 'text', content }] }, contextRevision: morning.context.contextRevision })`" + `
- **Private UI Backend (` + "`ui.server`" + ` & ` + "`morning.call`" + `)**:
  - ` + "`await morning.call(handlerName, args)`" + ` invokes a **named export** of the module declared in ` + "`ui.server`" + ` (e.g. ` + "`export function getStatus(input) { return { ok: true }; }`" + `; ` + "`export *`" + ` and ` + "`default`" + ` are forbidden).
  - Declare handler metadata in ` + "`ui.server.handlers.<name>`" + `: ` + "`\"readOnly\": true`" + ` allows execution in read-only slots and ` + "`morning plugin shot`" + ` (` + "`X-Morning-View-Scope: write=0`" + `); ` + "`\"viewerCallable\": true`" + ` explicitly allows non-admin workspace viewers to invoke the handler on ` + "`workspace`" + `-visible plugins (add ` + "`\"readOnly\": true`" + ` as well when it must also run in read-only slots).
- **View Configuration (` + "`GET /api/v1/views/plugin/:name/config`" + `)**:
  - Host and ` + "`ui.server`" + ` handlers read secret-free configuration via ` + "`GET /api/v1/views/plugin/<name>/config`" + ` (` + "`writeOnly`" + ` keys are never exposed to browser views; backend scripts receive them in ` + "`morning.context.config`" + `).
- **Persistent State (` + "`morning.kv`" + `)**:
  - ` + "`await morning.kv.get(key)`" + `, ` + "`await morning.kv.set(key, value, expectedRevision?)`" + `, ` + "`await morning.kv.delete(key, expectedRevision?)`" + `.
- **Files (` + "`morning.files`" + `)**:
  - ` + "`morning.files.url(ref)`" + `, ` + "`await morning.files.get(ref, options?)`" + `, ` + "`await morning.files.choose(options?)`" + `, ` + "`await morning.files.upload(blob, options?)`" + `, ` + "`await morning.files.save(options)`" + `.
- **Host UI & Navigation (` + "`morning.ui`" + ` & top-level helpers)**:
  - ` + "`await morning.ui.setHeader(spec)`" + `, ` + "`morning.ui.onAction(fn)`" + `, ` + "`await morning.ui.setHeight(px)`" + `, ` + "`await morning.ui.openPage(pageID, options?)`" + `, ` + "`await morning.ui.toast({ kind: 'info' | 'success' | 'error', message })`" + `, ` + "`await morning.ui.copyText(text)`" + `.
  - ` + "`await morning.openMessage(ref, { peek: true })`" + `, ` + "`await morning.openEntity(identityURI)`" + `, ` + "`await morning.openExternal(url)`" + `.
- **Live Events & Lifecycle**:
  - ` + "`const unsub = morning.onEvent((ev) => { /* refresh view on plugin/channel events */ })`" + `
  - ` + "`morning.onContext((ctx) => { ... })`" + `, ` + "`morning.onTheme((theme) => { ... })`" + `, ` + "`morning.onVisibility((vis) => { ... })`" + `.

## 3. ` + "`morning-kit`" + ` Components, Charts & Tables
` + "`window.morningKit`" + ` and ` + "`kit.css`" + ` are automatically available in every sandboxed view:
- **Charts**: ` + "`morningKit.chart(containerEl, { type: 'bar' | 'horizontalBar' | 'line' | 'area' | 'pie' | 'donut', data: [{ label, value, color? }], height?: 240, showValues?: true, showLegend?: true, formatValue?: (v) => String(v) })`" + ` — zero-dependency theme-aware SVG charts.
- **Tables**: wrap ` + "`<table class=\"mk-table\">`" + ` in ` + "`<div class=\"mk-table-wrap\">`" + `; use ` + "`class=\"mk-num\"`" + ` for right-aligned tabular numbers, ` + "`mk-table--compact`" + ` for dense grids, and ` + "`mk-table--sticky`" + ` for sticky headers.
- **Web Components**: ` + "`<mk-icon>`" + `, ` + "`<mk-avatar>`" + `, ` + "`<mk-markdown>`" + `, ` + "`<mk-media>`" + `, ` + "`<mk-time>`" + `, ` + "`<mk-scroll-view>`" + `, ` + "`<mk-split-pane>`" + `, ` + "`<mk-menu>`" + `, ` + "`<mk-popover>`" + `, ` + "`<mk-composer>`" + `.
- **Layout & Surface classes**: ` + "`.mk-card`" + `, ` + "`.mk-stack`" + `, ` + "`.mk-row`" + `, ` + "`.mk-badge`" + `, ` + "`.mk-btn`" + `, ` + "`.mk-empty`" + `.

## 4. Theme CSS Variables (` + "`--morning-*`" + `)
Always style with morning's theme tokens so light and dark modes match the host seamlessly:
- Surfaces: ` + "`--morning-background`" + `, ` + "`--morning-card`" + `, ` + "`--morning-muted`" + `, ` + "`--morning-hover`" + `, ` + "`--morning-popover`" + `
- Text: ` + "`--morning-foreground`" + `, ` + "`--morning-muted-foreground`" + `, ` + "`--morning-faint`" + `
- Borders & Inputs: ` + "`--morning-border`" + `, ` + "`--morning-border-subtle`" + `, ` + "`--morning-input`" + `, ` + "`--morning-ring`" + `
- Semantic accents: ` + "`--morning-primary`" + `, ` + "`--morning-primary-foreground`" + `, ` + "`--morning-success`" + `, ` + "`--morning-warning`" + `, ` + "`--morning-destructive`" + `
- Radii: ` + "`--morning-radius-card`" + `, ` + "`--morning-radius-control`" + `

## 5. ` + "`configSchema`" + ` Semantic Resource Pickers
Declare configurable tables, channels, and secrets in ` + "`configSchema`" + ` (permissions come from ` + "`permissions`" + `; ` + "`configSchema`" + ` lets users pick which targets the plugin operates on):
` + "```json" + `
{
  "type": "object",
  "required": ["sourceTable"],
  "properties": {
    "sourceTable": {
      "type": "object",
      "title": "Source Table",
      "format": "morning-table",
      "x-morning-access": "read",
      "x-morning-public": true,
      "x-morning-fields": [
        { "alias": "status", "title": "Status", "kind": "select", "required": true }
      ]
    },
    "channels": {
      "type": "array",
      "title": "Channels",
      "items": { "type": "string", "format": "morning-channel" },
      "x-morning-access": "read",
      "x-morning-public": true
    }
  }
}
` + "```" + `
- Table picker shape at runtime: ` + "`config.sourceTable = { table: \"<nodeID>\", fields: { status: \"<fieldID>\" } }`" + `.
- Mark sensitive top-level string fields with ` + "`\"writeOnly\": true`" + ` so they are masked in admin UI and never exposed to browser views.

## 6. Declarative ` + "`board.json`" + ` Pages
Declare a page with ` + "`\"board\": \"board.json\"`" + ` (along with ` + "`\"permissions\": [\"library.read\"]`" + ` when querying Library tables) **only** when every widget queries a real morning Library table (via workspace node ID, ` + "`{\"$config\": \"<key>\"}`" + `, or ` + "`{\"$template\": \"<tpl>\"}`" + `).
- **Static or synthetic data**: ` + "`board.json`" + ` cannot render inline static numbers or mock datasets — use an HTML/TSX ` + "`entry`" + ` page instead.
- **Schema**: ` + "`version`" + ` must be ` + "`1`" + `; every widget needs a unique non-empty ` + "`id`" + `, a string ` + "`title`" + `, and ` + "`type`" + ` in ` + "`\"kpi\" | \"bar\" | \"line\" | \"table\" | \"plugin\"`" + `. Optional ` + "`op`" + ` must be one of ` + "`\"count\" | \"countDistinct\" | \"sum\" | \"avg\" | \"min\" | \"max\"`" + `; optional ` + "`tableID`" + ` must be a valid workspace node ID string or ` + "`$config`/`$template`" + ` object.
` + "```json" + `
{
  "version": 1,
  "widgets": [
    { "id": "total", "type": "kpi", "title": "Total Rows", "span": 6, "op": "count", "tableID": { "$config": "sourceTable" } },
    { "id": "recent", "type": "table", "title": "Recent Records", "span": 12, "limit": 20, "tableID": { "$config": "sourceTable" } }
  ]
}
` + "```" + `

## 7. Authoring Workflow (` + "`plugin.read`" + ` / ` + "`plugin.create`" + ` / ` + "`plugin.edit`" + ` / ` + "`plugin.fork`" + `)
1. Create a new local plugin with ` + "`plugin.create`" + ` (UTF-8 files, minimal ` + "`permissions`" + `, omit ` + "`permissions`" + ` for zero-privilege pure UI).
2. Inspect current files and digest with ` + "`plugin.read`" + ` before editing.
3. Apply atomic edits with ` + "`plugin.edit`" + ` passing ` + "`ifMatchDigest`" + ` and ` + "`ops`" + ` (` + "`replace`" + `, ` + "`putFile`" + `, ` + "`deleteFile`" + `, ` + "`patchManifest`" + `).
4. To customize an ` + "`installed`" + `, ` + "`dev`" + `, or ` + "`builtin`" + ` plugin, call ` + "`plugin.fork`" + ` first.
5. Do **not** use ` + "`new Function`" + ` or ` + "`eval`" + ` inside ` + "`execute`" + ` scripts (for example, to syntax-check JS); ` + "`plugin.create`" + ` and ` + "`plugin.edit`" + ` already bundle and validate views automatically.
`

// MorningViewBuiltinSkill returns the on-demand built-in morning-view development guide Skill.
func MorningViewBuiltinSkill() model.Skill {
	return model.Skill{
		ID:          model.SkillMorningViewID,
		Name:        morningViewSkillName,
		Description: morningViewSkillDescription,
		Content:     morningViewSkillContent,
		Source:      model.SkillSourceBuiltin,
	}
}
