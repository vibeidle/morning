# morning Channel Developer Guide

A **Channel** connects an external messaging platform, coding agent, or custom source to a morning server. morning invokes downstream tools on the Channel and receives upstream events and directory updates from it.

API contracts are split across two OpenAPI 3.1 specs:

- **Downstream Channel contract** ([openapi.json](openapi.json)): Channel-served routes (`GET /tools`, `POST /call`, `GET /resources`, `POST /resources/read`, `GET/HEAD /files/*`), wire data types, and `/api/channel/tasks`.
- **Upstream morning HTTP API** ([internal/morning/docs/openapi.json](../../internal/morning/docs/openapi.json), also served interactively at `/docs`): registration (`POST /api/channel`), tunnel upgrade (`GET /api/channel/tunnel`), event reporting (`POST /api/channel/events`), and heartbeats (`POST /api/channel/heartbeat`).

> For packaging, supervising, and distributing a standalone Channel Engine alongside a Morning Admin Plugin (`morning-plugin-<platform>` + orphan `manifests` branch), see [Engine-Backed Channel Plugins](../plugins/channel-engine-guide.md).

## Conformance Tiers

Choose the lowest tier that fits your source. Every Channel must expose tool declarations (`GET /tools` over HTTP or `tools/list` over JSON-RPC).

| Tier | Target Use Case | Required Tools | Required Events | Optional Capabilities |
| --- | --- | --- | --- | --- |
| **t0** | Send-only IM / notification sink | `message.send` | None | `channel.info`, custom tools, `tools.changed` |
| **t2** | Source-authoritative readable IM / Agent + live events | `session.list`, `session.get`, `message.list`, `message.get` | `message.created`, `message.updated`, `message.removed` (as applicable) | `message.send`, `message.search`, `submessage.list`, `subsession.get`, `file.resolve`, `GET/HEAD /files/*`, `ui://` resources (`ui://manifest`, `skill://<name>/SKILL.md`), `resources.changed`, `channel.updated` |
| **t3** | Full directory sync (contacts & groups) | All **t2** tools + `sync.pull` (streaming), `contact.get`, `group.get` | All **t2** events + `sync.delta` | Same optional capabilities as **t2** |

Standard tool names (`session.list`, `message.list`, `message.send`, `submessage.list`, `sync.pull`, etc.) use morning's fixed schema, `readOnly`, and streaming semantics. Paginated read tools return bidirectional cursors (`before_cursor` / `after_cursor`) only when the corresponding `has_more_*` flag is `true`, and reject cursors whose filter hash does not match the current query.

## Connection Modes

morning supports three transports between the server and a Channel:

- **Local stdio JSON-RPC 2.0 (`stdio`)**: morning spawns a local Channel process and exchanges NDJSON JSON-RPC 2.0 messages over stdin/stdout (default for Python and TypeScript scaffolds), reporting upstream events with `morning/events.report`. Keep stdout strictly JSON-RPC; write logs to stderr.
- **Local Unix socket / Remote HTTP over yamux (`yamux`)**: Register first with `POST /api/channel` (over morning's local Unix socket or HTTP API) to obtain the Channel binding, then upgrade `GET /api/channel/tunnel` with yamux multiplexing to serve the downstream HTTP routes in [openapi.json](openapi.json) (`GET /tools`, `POST /call`, `GET /resources`, `POST /resources/read`, `GET/HEAD /files/*`) while reporting events via `POST /api/channel/events`. Use the Go SDK in `pkg/channel` (`--lang go --transport yamux`).
- **Remote WebSocket JSON-RPC 2.0 (`ws`)**: Register first with `POST /api/channel`, then upgrade `GET /api/channel/tunnel` using the `morning.jsonrpc.v1` WebSocket subprotocol to handle `tools/list`, `tools/call`, and optional `resources/list` / `resources/read`, while reporting upstream events via `POST /api/channel/events`.

## Response and Error Envelope

All JSON-envelope routes use a string semantic `code` field; HTTP status is conveyed solely by the HTTP status line:

```json
// Success (omit data when there is no payload)
{ "code": "ok", "data": { ... } }

// Failure
{
  "code": "channel.tool_not_found",
  "message": "Tool not declared by this Channel."
}
```

- Always emit `"code": "ok"` on successful JSON envelopes.
- Use dot-separated lowercase semantic codes on failure (for example `channel.tool_not_found` with HTTP `404` for an undeclared tool, `common.not_found` with HTTP `404` for a missing session/message/resource, `channel.action_required` with HTTP `503` when source-side manual action is needed, `common.invalid_argument` with HTTP `400`).
- Over JSON-RPC (`stdio` / `ws`), return `"error": { "code": 404, "message": "...", "data": { "code": "channel.tool_not_found" } }` for undeclared tools and `"data": { "code": "common.not_found" }` for missing records so morning refreshes tool declarations only when a tool is missing.

## Quickstart

Scaffold a runnable Channel project offline and verify it with the black-box conformance harness:

```sh
morning channel create sample --tier t2
cd sample
morning channel check --transport stdio --tier t2 -- python3 channel.py
```

Useful scaffold flags:

- `--lang python|ts|go` (defaults to `python`, or `go` when `--transport yamux`)
- `--transport stdio|ws|yamux` (defaults to `stdio`, or `yamux` for `go`)
- `--tier t0|t2|t3` (defaults to `t2`)
- `--with-ui` to include a zero-build `ui://manifest` view

## Built-In Conversation View & Standard Payload Fields

IM Channels that declare `{"builtinView": "conversation"}` in `ui://manifest` (or omit `ui://manifest` entirely) render directly in morning's built-in Conversation View without shipping a custom frontend bundle. Minimal Channels that only populate `content` and `media` work out of the box with graceful fallbacks; Channels can progressively populate optional standard payload schemas in [openapi.json](openapi.json) (`MessagePayload` and `SessionPayload`, also typed in Go via `pkg/channel/content`) to unlock rich components:

- **`Message.payload` (`MessagePayload`)**: `quote` (jumpable reply & excerpt highlights), `link` (`kind`: `article|video|live|product|post|music|app`, `aspectRatio`, `metrics`, `status`), `location` (map preview & live location), `contact`, `forward` (nested multi-level viewer), `transcript` / `transcriptState`, `entities` (UTF-16 rich text formatting, code blocks, spoilers, mentions, custom emoji), `sender` (`handle`, `title`, `role`, `bot`, `avatar`), `meta` (`editedAt`, `pinned`, `delivery`, `albumID`, `recalled`), `mediaHints` (index-aligned per-attachment `waveform`, `spoiler`, `presentation`, `preview`), `forwardOrigin`, `reactions`, `poll`, `notice`, `announcement`, `call`, `payment`, `inlineKeyboard`, `post`, and `event` (standardized system event `kind`).
- **`Session.payload` (`SessionPayload`)**: `chatType`, `handle`, `description`, `pinned`, `muted`, `archived`, `unreadCount`, `unreadMentionsCount`, `lastReadMessageID`, `memberCount`, `onlineCount`, `online`, `pinnedMessages`, and `readOnlyReason`.
- All new payload fields are optional and backward-compatible with Channel Protocol v1; `Message.type` and `Media` stay unchanged, and unknown or malformed fields degrade gracefully.
