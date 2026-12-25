import type { Page } from "@playwright/test";

const id = (prefix: string, ending: string) => `${prefix}_${ending.padStart(26, "0")}`;
const today = new Date();
today.setHours(16, 29, 0, 0);
export const at = today.toISOString();
export const weekly = { id: id("task", "b1"), name: "每周一整理客户回访", action: { kind: "function", function: "demo.write" }, trigger: "cron", cron: "0 9 * * 1", enabled: true, messageFilters: [], sessionRules: [], events: [] };
export const automations = [weekly, { ...weekly, id: id("task", "b2"), name: "每小时检查新线索", action: { ...weekly.action, function: "demo.reports.prepare" }, trigger: "interval", everySeconds: 3600, enabled: false }, { ...weekly, id: id("task", "b3"), name: "季度复盘", action: { ...weekly.action, function: "demo.reports.write" }, trigger: "manual", enabled: false }];
const run = (
  ending: string,
  originKind = "api",
  automationID = "",
  extra: { title?: string; summary?: string; insertedRows?: number } = {},
) => ({
  id: id("run", ending),
  automationID,
  originKind,
  status: "succeeded",
  stage: "",
  startedAt: at,
  finishedAt: at,
  completedSteps: 0,
  totalSteps: -1,
  error: "",
  title: extra.title ?? "",
  summary: extra.summary ?? "",
  insertedRows: extra.insertedRows ?? 0,
});
export const [cached, direct, first, second, archive, oldest] = [
  run("b1", "schedule", weekly.id, { title: weekly.name }),
  run("b2", "api", "", { title: "Prepare report", summary: "Report ready" }),
  run("a1", "chat", "", { insertedRows: 2 }),
  run("a2", "chat"),
  run("c1", "api", "", { title: "Archive report" }),
  run("c2", "api", "", { title: "Oldest report" }),
];
const spacer = (offset: number) => Array.from({ length: 18 }, (_, index) => run((offset + index).toString(16), "chat"));
const runs = [cached, direct, first, second, ...spacer(256), archive, ...spacer(512), oldest];
export const record = { id: id("as", "10"), createdAt: at, updatedAt: at, lastSeq: 8 };
export const webhook = { id: id("wh", "35"), url: "https://hooks.example.invalid/incoming", events: ["message.created"], sessionRules: [], status: "enabled", updatedAt: at };
export const outbox = [{ id: id("out", "61"), totalCount: 3, doneCount: 1, status: "done", createdAt: at }, { id: id("out", "62"), totalCount: 1, name: "季度提醒", status: "draft", createdAt: at }];
export const keys = [
  { id: id("key", "51"), name: "本机管理员", key: "synthetic-local-administrator", admin: true, readOnly: true, status: 1 },
  { id: id("key", "52"), name: "报表脚本", key: "synthetic-report-credential", allChannels: true, allChannelsReadOnly: true, status: 1, lastUsedAt: at },
  { id: id("key", "53"), name: "接入脚本", key: "synthetic-channel-registration", channelAccess: true, morningAccess: false, status: 1 },
];
export const entities = ["Alex", "Morgan"].map(name => ({
  identityURI: `morning://channels/lab/contacts/${name.toLowerCase()}`,
  channelID: "lab",
  channelType: "demo",
  kind: "contact" as const,
  sourceID: name.toLowerCase(),
  name,
  refCount: 0,
  orphaned: false,
  createdAt: at,
}));
export const remote = { id: id("mo", "64"), name: "Lab", alias: "Lab alias", enabled: false, local: false, url: "http://127.0.0.1:9", sharedChannelPermissions: [], receivedChannelIDs: [] };
const skills = [
  { id: "weekly_report", name: "周报整理", description: "按项目整理进度与下周计划", content: "按项目分组", source: "user", disabled: false, overridden: false, readOnly: false, updatedAt: at },
  ...["monthly_0000a1", "monthly_0000a2"].map(id => ({ id, name: "月报", description: "导出明细", content: "导出明细", source: "user", disabled: false, overridden: false, readOnly: false, updatedAt: at })),
];
export const lists: Record<string, unknown[]> = {
  runs: [...runs].reverse(), agentsessions: [record], automations, webhooks: [webhook], outbox, directory: entities,
  channels: [{ id: "lab", type: "demo", name: "Lab account", morningName: "Lab", online: true }], remotes: [remote],
  files: [{ id: id("file", "11"), name: "Quarterly report.pdf", ref: "morning://files/report", size: 1024, status: "success", createdAt: at }],
  skills, tools: [],
  modelproviders: [{ id: "demo", name: "Local provider", preset: "openai", protocol: "openai-responses", baseURL: "https://api.openai.com/v1", apiKey: "", compat: {}, disabled: false, headers: [], models: [], weight: 1, source: "" }],
  apikeys: keys, storages: [{ id: "local", name: "Local storage", type: "local", isDefault: true }],
};

export async function listFixture(page: Page, state: { empty?: boolean; failed?: boolean; reader?: boolean } = {}) {
  const reads: string[] = [];
  const writes: string[] = [];
  await page.route("**/api/**", async route => {
    const request = route.request();
    const url = new URL(request.url());
    const path = url.pathname.replace(/^\/api\/v1\//, "");
    const ok = (data: unknown) => route.fulfill({ json: { code: "ok", data } });
    if (request.method() !== "GET") {
      if (path === "workspace/search") return ok({ items: [], pagination: {} });
      if (path === "call" && request.postDataJSON()?.name === "system.audit") {
        const { id: receiptID } = request.postDataJSON().args;
        if (receiptID === "report") return ok({ output: JSON.stringify([{ id: "report", rootID: "report", name: "demo.prepare", status: "succeeded", writeAttempted: false }]) });
        if (receiptID === "original") return ok({ output: JSON.stringify([{ id: "original", rootID: "original" }, { id: "write", rootID: "original", parentID: "original", name: "table.upsert", definition: '{"definitionID":"table.upsert"}', output: JSON.stringify({ requestID: "saved", status: "committed", committed: true, items: ["alpha", "beta"].map(rowID => ({ nodeID: "customers", rowID, action: "insert", status: "applied" })) }) }]) });
      }
      writes.push(path);
      return route.fulfill({ status: 403, json: { code: "common.permission_denied", message: "Fixture is read-only" } });
    }
    reads.push(path);
    if (path === "chat/config") return ok({ modelID: "", recentMessages: 20, maxSteps: 16, timeoutSeconds: 1800 });
    if (state.reader && path === "me") return ok({ admin: false, apiKeyID: "reader", channelPermissions: [] });
    if (path in lists) {
      if (state.failed) return route.fulfill({ status: 400, json: { code: "common.invalid_argument", message: "Fixture read failed" } });
      const payload = { items: state.empty ? [] : lists[path], pagination: {} };
      return ok(path === "directory" ? { ...payload, coverage: { excludedChannels: [] } } : payload);
    }
    if (path.startsWith("runs/")) {
      const item = runs.find(candidate => `runs/${candidate.id}` === path);
      if (item) return ok({ ...item, config: item === cached ? { name: weekly.name } : { plugin: { function: { title: item === archive ? "Archive report" : "Prepare report" } } }, steps: [],
        targets: [{ ref: { nodeID: "customers" }, rowID: "alpha" }], ...(item === direct ? { scriptReceiptID: "report", result: { text: "Report ready\nDetails belong in the report" } } : {}), ...(item === first ? { scriptReceiptID: "original" } : {}) });
    }
    if (path === `agentsessions/${record.id}`) return ok(record);
    if (path === `agentsessions/${record.id}/entries`) return ok({ items: [{ id: "input", role: "user", content: [{ role: "user", parts: [{ type: "text", text: "私人消息不作标题" }] }] }], pagination: {} });
    if (path === `webhooks/${webhook.id}`) return ok(webhook);
    const skill = skills.find(item => path === `skills/${item.id}`);
    if (skill) return ok(skill);
    if (path === "identities/detail") {
      const uri = url.searchParams.get("uri");
      const item = entities.find(candidate => candidate.identityURI === uri);
      if (item) return ok({ ...item, note: "", hasIdentityRow: false });
    }
    if (path === "identities/references") return ok({ items: [], pagination: {} });
    const detail = [...outbox, ...automations].find(item => path === `outbox/${item.id}` || path === `automations/${item.id}`);
    if (detail) return ok(detail);
    if (path === "plugins") return ok({ items: [
      { name: "demo", enabled: true, functions: [
        { name: "demo.write", description: "Write a follow-up", inputSchema: { type: "object", required: ["message"], properties: { message: { type: "string" } } }, parameters: { table: "table" }, poolOutput: false },
        { name: "demo.reports.write" },
      ], documents: [] },
      { name: "demo.reports", enabled: true, functions: [{ name: "demo.reports.prepare" }], documents: [] },
    ] });
    return route.continue();
  });
  return { reads, writes };
}
