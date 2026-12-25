import type { Page } from "@playwright/test";

export const created = "2026-11-24T16:29:00+08:00";
export const updated = "2026-11-24T16:31:00+08:00";
const paged = (items: unknown[]) => ({ items, pagination: { has_more_before: false, has_more_after: false } });
const scope = { channelID: "ch_lab", sessionIDs: ["session_q1", "session_q2"] };
const table = { nodeID: "node_customers", admissionPath: "/topic/Original/Customers.data" };
export const automation = {
  id: "task_weekly", name: "Weekly contact review", subject: "local_admin", trigger: "cron", cron: "0 9 * * 1", enabled: true,
  action: { kind: "function", function: "demo.write", input: {}, arguments: { table: { ref: table } } }, argumentPaths: { table: "/topic/Renamed/Customers.data" },
  sessionRules: [scope], messageFilters: [], senders: { allow: [], deny: [] }, events: [], createdAt: created, updatedAt: updated,
};
export const run = {
  id: "run_weekly", automationID: automation.id, channelID: scope.channelID, sessionID: scope.sessionIDs[0], originKind: "schedule",
  status: "succeeded", stage: "completed", completedSteps: 1, totalSteps: 1, error: "", startedAt: created, finishedAt: updated,
};
export const runDetail = { ...run, config: { name: automation.name, plugin: { package: "demo.reports", name: "demo.reports.write" }, invocation: {} },
  targets: [{ ref: table }, { ref: { nodeID: "node_missing", admissionPath: "/topic/Archive/Customers.data" }, rowID: "row_original" }],
  result: { text: "Reviewed 8 contacts", data: { reviewed: 8 }, limitations: ["One source was offline"] }, steps: [], stepsPagination: {} };
export const channel = { id: scope.channelID, alias: "Lab", displayName: "account", name: "lab-local", accountID: "lab-source", selfID: "lab-self", type: "demo",
  remote: false, online: false, morningName: "local", messageBackupEnabled: true, messageBackup: { status: "waiting", sessions: 3, completedSessions: 1, messageCount: 8 } };
export const webhook = { id: "whk_delivery", metadata: { name: "Delivery hook" }, url: "http://127.0.0.1:9/synthetic", secret: "whsec_synthetic",
  status: "enabled", events: ["message.created"], sessionRules: [scope], createdAt: created, updatedAt: updated };
export const delivery = { id: "whc_fixture", webhookID: webhook.id, url: webhook.url, startedAt: created, finishedAt: updated,
  event: { type: "message.created", channelID: channel.id, source: "/channels/ch_lab", time: created, data: { sessionID: "session_q1", content: "Synthetic delivery body" } },
  status: "failed", statusCode: 503, responseBody: "Synthetic response", responseTruncated: true, error: "Service unavailable" };
export const record = { id: "as_fixture", compactionID: "ae_compacted", lastSeq: 8, createdAt: created, updatedAt: updated };
export const entries = [
  { id: "ae_input", seq: 7, sessionID: record.id, kind: "input", role: "user", startedAt: created, content: [{ role: "user", parts: [{ type: "text", text: "Review my contacts" }] }] },
  { id: "ae_call", seq: 8, sessionID: record.id, kind: "message", role: "assistant", modelID: "provider-a/logical-fast", startedAt: updated, content: [{ role: "assistant", parts: [{ type: "tool_call", toolCall: { id: "call_fixture", name: "demo.reports.write", arguments: { count: 8 } } }] }] },
];

export async function detailFixture(page: Page) {
  const data: Record<string, unknown> = {
    [`automations/${automation.id}`]: automation, [`automations/${automation.id}/sessions`]: { items: [{ channelID: channel.id, sessionID: run.sessionID, pendingMessageID: "msg_waiting", skippedCount: 0, updatedAt: updated }] },
    runs: paged([run]), [`runs/${run.id}`]: runDetail, channels: paged([channel]), [`channels/${channel.id}`]: channel,
    [`channels/${channel.id}/contacts`]: paged([]), [`channels/${channel.id}/tasks`]: { items: [] },
    [`webhooks/${webhook.id}`]: webhook, [`webhooks/${webhook.id}/calls`]: paged([delivery]),
    [`agentsessions/${record.id}`]: record, [`agentsessions/${record.id}/entries`]: paged(entries), ...Object.fromEntries(entries.map(entry => [`agententries/${entry.id}`, entry])),
  };
  await page.route("**/api/v1/**", route => {
    const url = new URL(route.request().url());
    const path = url.pathname.slice("/api/v1/".length);
    if (route.request().method() !== "GET") return route.fulfill({ status: 403, json: { code: "common.permission_denied", message: "Read-only fixture" } });
    if (path === "workspace/files" && url.searchParams.get("nodeID") === table.nodeID) return route.fulfill({ json: { code: "ok", data: { id: table.nodeID, kind: "table", name: "Customers.data", path: automation.argumentPaths.table } } });
    if (path === "workspace/files" && url.searchParams.get("nodeID") === "node_missing") return route.fulfill({ status: 404, json: { code: "common.not_found", message: "Original target no longer exists" } });
    return Object.hasOwn(data, path) ? route.fulfill({ json: { code: "ok", data: data[path] } }) : route.fallback();
  });
  return data;
}
