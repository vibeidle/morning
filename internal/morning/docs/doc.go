// Package docs owns morning's API annotation entry point, generated specification, and documentation pages.
package docs

//	@title					morning API
//	@version				(dev)
//	@description			morning HTTP API. See /docs/openapi.json for exact schemas, parameters, and security definitions.
//	@servers.url			/
//	@servers.description	Current morning service

//	@securityDefinitions.bearerauth	BearerAuth
//	@description					API key; enter only the raw key and let the client add the Bearer prefix. Administration requires admin; other operations require the corresponding Channel tool or channelAccess grant.

//	@securityDefinitions.apikey	CookieAuth
//	@in							cookie
//	@name						morning_session
//	@description				Same-origin browser session Cookie; /api/v1/login sets an HttpOnly Cookie that the docs page cannot read or manually set. The actual name follows service configuration.

//	@tag.name			General
//	@tag.description	HTTP health checks and file content access outside /api/v1.

//	@tag.name			Authentication
//	@tag.description	Administrator-key login, logout, and current principal; administrator sessions and Bearer credentials authenticate subsequent APIs.

//	@tag.name			APIKey
//	@tag.description	Administrators manage instance API keys; key changes immediately affect subsequent authentication.

//	@tag.name			Morning chat
//	@tag.description	Administrator-only conversations, independent of Channels.

//	@tag.name			Channel
//	@tag.description	Manage connections, configuration, and message backups together; query contacts, groups, sessions, and messages; send messages, sync information, and proxy source access.

//	@tag.name			Channel access
//	@tag.description	Adapter registration, connection, heartbeat, events, sync, and upstream media; uses the accessing API key or the local socket.

//	@tag.name			Outbox
//	@tag.description	Persistent send tasks and scheduled batches; query delivery status and explicitly cancel or retry.

//	@tag.name			Webhook
//	@tag.description	Subscribe to real-time events, configure event callbacks, and query send records; WebSocket subscriptions and webhook callbacks are separate event consumption methods.

//	@tag.name			File
//	@tag.description	Globally shared file metadata, uploads, download authorization, and deletion.

//	@tag.name			Workspace
//	@tag.description	Read and write virtual documents, dashboards, logical tables, and durable write receipts; writes require administrator authority and reads allow workspaceRead keys.

//	@tag.name			Entity
//	@tag.description	Deterministic cross-channel identities, notes, labels, person links, and Library references for people and groups; trigger selection grants no management rights.

//	@tag.name			Automation
//	@tag.description	Configure scheduled, message, and event Automation rules executing scripts, agents, or installed plugin functions, and trigger Runs.

//	@tag.name			Run
//	@tag.description	A Run represents one execution (script, agent, or plugin function) with unified trace, optional same-session continuation, and independent Agent session details; cancellation and deletion do not undo completed external actions.

//	@tag.name			Agent session
//	@tag.description	Agent sessions and their entries are read-only records. For an active built-in Chat turn, send additional input with POST /api/v1/chat/messages or cancel it with POST /api/v1/chat/sessions/{sessionID}/cancel.

//	@tag.name			Skill
//	@tag.description	Instance-shared reusable instructions, processing steps, and examples.

//	@tag.name			Tool
//	@tag.description	Executable built-in tools, tool instances, and read-only configuration templates.

//	@tag.name			Model
//	@tag.description	Model providers, available models, model capabilities, and connectivity checks.

//	@tag.name			System
//	@tag.description	Administrators manage instance deployment, storage, LAN sharing, link, and business system settings.
