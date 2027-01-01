package mcp

// Instructions is the static, compact initialize.instructions text returned to MCP clients.
// It is kept within 2000 characters to preserve client context budget.
const Instructions = `Morning aggregates multi-channel conversations, contacts/groups, Library docs & structured tables, files, outbox, automations, bots, pipelines, plugins, and analysis tools.

Endpoints & Tool Modes:
- POST /mcp (Full): exposes Morning built-in tools directly with underscore names (e.g. message_search, doc_read, table_query, local_agent_list) plus search, call, and execute.
- POST /mcp?tools=on-demand (On-Demand): exposes only search, call, and execute for minimal context overhead.

Using search, call, and execute:
- Use search(q / names / domain / kind / channel) to discover dynamic tools (Channel extensions, enabled agent-visible plugins, configured HTTP tools) and inspect full schemas.
- Use call({name, args, channel?}) to run any authorized tool; built-in names accept both dotted (message.search) and underscore (message_search) forms. Always pass channel for Channel extension tools.
- Use execute({code, input?}) to run sandboxed JS/TS combining morning.call(name, args, {channel}), morning.llm.generate, and morning.agent.run. Do not call analyze.map or analyze.reduce inside execute; invoke them directly.

URI & Safety Conventions:
- Message URI: morning://channels/{channelId}/sessions/{sessionId}/messages/{messageId} (each opaque ID independently percent-encoded; readable via MCP resources/read).
- Identity URI: morning://channels/{channelId}/contacts/{sourceId} or morning://channels/{channelId}/groups/{sourceId}.
- Prefer outbox_draft (outbox.draft) before sending external messages unless the user explicitly requests immediate delivery.`
