# Changelog

All notable external contract and breaking changes to `morning` are documented in this file.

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
