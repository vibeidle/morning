# Changelog

All notable external contract and breaking changes to `morning` are documented in this file.

## Unreleased

### Plugin Manifest v1 & Open-Source Distribution (Backward-Compatible)

- **Localized Plugin Metadata & READMEs**: Added optional backward-compatible top-level `titles` and `descriptions` locale maps to `plugin.json` (with unified BCP 47 fallback chains across backend and embedded Web Console) and automatic recognition of up to 8 root `README.<locale>.md` files (merged into a single locale-following **README** tab in the plugin Overview view while keeping `EffectiveDocs()`/`SearchDocuments()` unchanged and `CHANGELOG.md` English-only). Plugins declaring top-level `titles`/`descriptions` should raise `engines.morning` (e.g. `>=0.0.4`).
- **Zero-Config GitHub Release Distribution**: Made standard GitHub Releases (`v*` SemVer tags) a first-class distribution path for `github:owner/repo` sources with zero-API-quota `HEAD /releases/latest` + `releases.atom` probing, readable `#vX.Y.Z` tag pinning (preserving tag casing instead of rewriting to 40-char SHAs), automatic plugin asset selection with `asset.digest`/`checksums.txt` SHA-256 verification, rate-limit handling with `source_archive_fallback` preview disclosure, and anti-downgrade guards across all update/switch/approval entrypoints. HTTP(S) Release Manifest v1 remains fully backward-compatible for closed-source and CDN distribution.
- **Unified Directory Auto-Discovery & Multi-Plugin Collection Repositories**: Added two-pass auto-discovery (`plugin.json`, `plugin/plugin.json`, `plugins/*/plugin.json`, `packages/*/plugin.json`, top-level `*/plugin.json`) without persisting discovered subdirectories into `source_spec`, plus `POST /api/v1/plugins/resolve-source` and Web Review collection cards so each plugin in a collection repository undergoes independent security review.
- **Cross-Source Same-Name Conflict Guard**: Blocked installing a plugin with an already-installed name from a different canonical source (`409 plugin.source_conflict`) across install, tool approval, and preview, preventing silent state or capability inheritance while preserving same-source and `dev` directory workflows.

### Channel Protocol v1 (Backward-Compatible)

- **Optional Channel `icon` Field**: Added backward-compatible optional `icon` (`ChannelIcon`) to Channel registration (`POST /api/channel`), `channel.info`, and `channel.updated` (`pkg/channel/model`, `docs/channel/openapi.json`, and `channels.icon_json` advancing database schema revision to `CurrentVersion = 5`). Channels may declare either a lowercase kebab-case Lucide icon name or a sanitized single-path SVG (`{path, viewBox?, mode?}`, `<= 2048` bytes, rendered with `currentColor`); omitted `icon` preserves existing built-in brand mark and fallback behavior.

### Plugin Managed Services

- **Supervised Plugin Services (`morning.exec`)**: Added host-managed long-running service primitives (`morning.exec.startService`, `stopService`, `listServices`) backed by the new `plugin_services` table (advancing database schema revision to `CurrentVersion = 4`). Supervised services receive host-owned `MORNING_PLUGIN_DATA_DIR`, `MORNING_SERVICE_SUPERVISED=1`, and `MORNING_CHANNEL_ADDRESS`, shut down gracefully on stdin EOF / host exit, and preserve desired state across restarts, upgrades, rollbacks, and approval gates.
- **Admin API & Embedded Web Console**: Added `/api/v1/plugins/{name}/plugin-services` list/stop endpoints, regenerated OpenAPI & Web API types, and added managed service visibility and stop controls in the plugin detail view.

## v0.0.2

### Streamable HTTP MCP Client

- **External MCP Servers & Two-Level Scope**: Added Streamable HTTP MCP Client support (`mcp_servers` table and `bots`/`automations` `mcp_bindings`, advancing database schema revision to `CurrentVersion = 3`). Servers support three-state scope (`disabled`, `enabled`, `on_demand`) with per-tool overrides, lazy pooled connections, progress-resetting timeouts, credential masking/redaction, and explicit Bot/Automation bindings.
- **Agent Runtime & Management Chat Integration**: Exposed external MCP tools (`mcp.<slug>.<tool>`) and built-in `mcp.list`, `mcp.resource_list`, `mcp.resource_templates`, `mcp.resource_read`, and admin-only `mcp.manage` through Morning's unified `search` / `call` / `execute` catalog with secret isolation and approval guards.
- **Embedded Web Console**: Added `/ai/mcp` server management pages (list, overview, dedicated tools & resources subpages with inline resource preview, guided create/edit form with live probe, JSON import, and local Magpie discovery), read-only MCP filter in `/ai/tools`, and Bot/Automation MCP binding editors.

### Database Migration Safety

- **Schema Versioning & Downgrade Guard**: Added `schema_meta` tracking (`CurrentVersion = 2`, with `v0.0.1` as implicit revision 1). Starting an older `morning` build against a newer database now fails closed with `schema.database_too_new` before mutating database or WAL files, and the desktop app displays the actionable diagnostic details instead of the generic offline page.
- **Pre-Migration SQLite Auto-Backup**: Upgrading an existing SQLite database now creates an atomic `VACUUM INTO` snapshot in `MORNING_HOME/backups/schema-v<from>-to-v<to>-<timestamp>/` (with `morning.db`, `workflow.db`, and `manifest.json`) before any schema DDL runs, retaining the earliest and latest snapshot per upgrade group across the 3 newest groups.
- **PostgreSQL Advisory Lock & Upgrade Warning**: PostgreSQL startup now serializes schema inspection, migration, and stamping per `current_schema()` with a session advisory lock and logs an upgrade warning (without credentials/DSN) recommending `pg_dump` or `scripts/upgrade`.
- **Extended Server Start Readiness Deadline**: `morning server start` now waits up to 10 minutes for startup readiness (including large-database backups and migrations) while keeping the 25-second deadline for local agent-session collectors.

## v0.0.1

### Initial Public Release

- **Message Hub Core**: Unified Go service (`github.com/vibeidle/morning`) for registering Channels over the Channel protocol (events, yamux tool invocation, full and incremental directory sync), federated message search, persistent outbox, Automations, Runs, built-in Chat, MCP server, and WebSocket event streams.
- **Embedded Web Console**: Built-in React/TypeScript console covering Chat, Automations, Library (documents, multi-view tables with grid/board/calendar/gantt views, dashboards), People & groups, Channels, Remote device links, Plugins, Settings, and interactive OpenAPI 3.1 docs (`/docs`).
- **Local Coding Agent Collection**: Built-in `morning` CLI session collection for `claude-code`, `codex`, `pi`, and `antigravity` (including Windows WSL2 passive collection).
- **Plugin & View Platform**: Manifest-driven plugins with atomic permissions, HTTP(S)/GitHub/npm distribution, sandboxed UI views (`morning-kit`), and workspace/channel slots.
- **Storage**: Supports SQLite and PostgreSQL 18.
- **Supported Release Platforms**:
  - macOS desktop app (`darwin/arm64`, Apple Silicon, Developer ID signed and notarized `.dmg`, signed `.tar.gz` in-app auto-updates).
  - Windows desktop app, CLI, and background service (`windows/amd64`, `morning_windows_amd64.exe` and `install.ps1`, Ed25519-signed in-app and CLI update packages).
  - Multi-architecture Docker image (`ghcr.io/vibeidle/morning` for `linux/amd64` and `linux/arm64`).
