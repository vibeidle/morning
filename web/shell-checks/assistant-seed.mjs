import assert from "node:assert/strict";
import http from "node:http";
import { randomBytes, randomUUID } from "node:crypto";
import { writeFile } from "node:fs/promises";

const origin = new URL(process.env.SHELL_BASE_URL), key = process.env.E2E_ADMIN_KEY;
const directory = `/topic/Q4-${randomUUID()}`, path = `${directory}/chat-results.data`;
const originalPath = `${directory}/original-fields.data`;
const plugin = `ui881${randomBytes(4).toString("hex")}`;
const requestID = () => {
  const time = Date.now().toString(16).padStart(12, "0"), random = randomBytes(10).toString("hex");
  return `${time.slice(0, 8)}-${time.slice(8)}-7${random.slice(0, 3)}-${(8 | (Number.parseInt(random[3], 16) & 3)).toString(16)}${random.slice(4, 7)}-${random.slice(7, 19)}`;
};
assert.equal(origin.hostname, "127.0.0.1");
assert.notEqual(origin.port, "5031");
assert.notEqual(origin.port, "8080");
assert.match(process.env.MORNING_HOME ?? "", /^\/tmp\/morning-[^/]+/);
assert.ok(key && process.env.ASSISTANT_FIXTURE_OUT);
const fake = http.createServer((request, response) => {
  const url = new URL(request.url ?? "/", "http://127.0.0.1");
  if (request.method === "GET" && url.pathname === "/models") {
    response.writeHead(200, { "Content-Type": "application/json" }).end(JSON.stringify({ data: [{ id: "issue-881-model" }] }));
    return;
  }
  if (request.method !== "POST" || url.pathname !== "/responses") return void response.writeHead(404).end();
  let raw = "";
  request.setEncoding("utf8");
  request.on("data", chunk => raw += chunk);
  request.on("end", () => {
    const body = JSON.parse(raw);
    const prompt = body.input?.findLast(item => item.role === "user")?.content;
    const ended = typeof prompt === "string" && prompt.match(/Run (run_[0-9a-z]+) has ended/);
    let call = !ended && prompt ? toolPending : undefined;
    if (ended && observedRunID !== ended[1]) {
      observedRunID = ended[1];
      call = { name: "run.list", args: { runID: observedRunID } };
    }
    if (call) {
      if (call === toolPending) toolPending = undefined;
      const responseBody = { id: `response_881_${++responseCount}`, object: "response", status: "completed", output: [{ type: "function_call", id: `fc_881_${responseCount}`, call_id: `call_881_${responseCount}`, name: "call", arguments: JSON.stringify(call), status: "completed" }], usage: { input_tokens: 20, output_tokens: 10, total_tokens: 30 } };
      if (body.stream) response.writeHead(200, { "Content-Type": "text/event-stream" }).end(`data: ${JSON.stringify({ type: "response.completed", response: responseBody })}\n\n`);
      else response.writeHead(200, { "Content-Type": "application/json" }).end(JSON.stringify(responseBody));
      return;
    }
    const answer = ended ? "Synthetic follow-up results are ready." : "The synthetic Run has started.";
    const frames = [
      { type: "response.output_text.delta", delta: answer },
      { type: "response.completed", response: { id: "response_881_text", status: "completed", output: [{ type: "message", role: "assistant", content: [{ type: "output_text", text: answer }] }], usage: { input_tokens: 10, output_tokens: 5 } } },
    ];
    response.writeHead(200, { "Content-Type": "text/event-stream" }).end(frames.map(frame => `data: ${JSON.stringify(frame)}\n\n`).join(""));
  });
});
let responseCount = 0, toolPending, observedRunID;

async function api(route, data, method = data === undefined ? "GET" : "POST") {
  const result = await fetch(new URL(`/api/v1/${route}`, origin), { method, headers: { Authorization: `Bearer ${key}`, "Content-Type": "application/json" }, body: data === undefined ? undefined : JSON.stringify(data) });
  const raw = await result.text();
  let body;
  try { body = JSON.parse(raw); } catch { assert.fail(`${route}: ${result.status} ${raw.slice(0, 500)}`); }
  assert.ok(result.ok && body.code === "ok", `${route}: ${result.status} ${JSON.stringify(body).slice(0, 500)}`);
  return body.data;
}
async function localAdmin(route, data) {
  return new Promise((resolve, reject) => {
    const request = http.request({ socketPath: `${process.env.MORNING_HOME}/run/channel.sock`, path: `/api/v1/${route}`, method: data ? "POST" : "GET", headers: { "Content-Type": "application/json" } }, response => {
      let text = "";
      response.setEncoding("utf8").on("data", chunk => text += chunk).on("end", () => resolve({ status: response.statusCode, ...JSON.parse(text) }));
    });
    request.on("error", reject).end(data && JSON.stringify(data));
  });
}
const openapi = await (await fetch(new URL("/docs/openapi.json", origin))).json();
for (const route of ["/api/v1/call", "/api/v1/chat/messages", "/api/v1/runs/{runID}"]) assert.ok(openapi.paths[route]);
assert.equal((await localAdmin("morning")).data.id, (await api("morning")).id);
fake.listen(0, "127.0.0.1");
await new Promise(resolve => fake.once("listening", resolve));
try {
  await api("call", { name: "table.batch", args: { requestID: requestID(), items: [{ kind: "patch", patch: `*** Begin Patch\n*** Add Directory: ${directory}\n*** End Patch` }] } });
  const seeded = await api("workspace/tables", { name: "Chat results", path, fields: [
      { name: "Name", kind: "text", primary: true },
      { name: "Status", kind: "select", config: { options: [{ name: "Contact", color: "blue" }, { name: "Won", color: "green" }] } },
      { name: "Notes", kind: "text" },
      { name: "Created at", kind: "createdAt" },
  ] });
  assert.equal(seeded.status, "committed");
  const table = seeded.items[0].nodeID;
  const history = await api(`workspace/tables/${table}/rows`, { rows: Array.from({ length: 10 }, (_, index) => ({ Name: `Previous customer ${index + 1}`, Status: "Won", Notes: "Synthetic history row." })) });
  assert.equal(history.status, "committed");
  const target = { inputSchema: { type: "object", required: ["table", "outputDir"], additionalProperties: false }, outputSchema: { type: "object" }, readOnly: false, coalesce: "none", parameters: { table: "table", outputDir: "outputDir" } };
  const manifest = { name: plugin, version: "1", description: "Synthetic Issue 881 verification fixture", functions: {
    collect: { ...target, description: "Start the synthetic completion Run", script: "start.js", surfaces: ["catalog"], outputKind: "run" },
    write: { ...target, description: "Write two synthetic follow-up rows", script: "write.js", surfaces: ["action"], outputKind: "table" },
  } };
  const scripts = {
    "start.js": `export default input => morning.call("run.start",{function:"${plugin}.write",input:{table:input.table}})`,
    "write.js": `export default input => {
      const table = input.table.ref.nodeID;
      if (input.table.ref.admissionPath === ${JSON.stringify(originalPath)}) {
        const schema = morning.call("table.schema", {table});
        const related = morning.call("table.query", {table,fields:[],limit:1}).items[0].rowID;
        const primary = " " + schema.table.primary + " ", notes = schema.fields.find(field => field.name === "Notes").id;
        const literal = "opt_abcdefghijklmnopqrst", option = schema.fields.find(field => field.name === "Status").config.options[0].id;
        const insert = (rows, fields, refs) => ({kind:"insert",table,rows,returning:{fields},...(refs && {refs})});
        const receipt = morning.call("table.batch", {requestID:morning.context.requestID,items:[
          insert([{客户名称:"Primary pine",Name:"松林工业"},{客户名称:"Primary north",Name:"Northstar Labs"}], ["Industry"], ["pine","north"]),
          insert([{Name:literal,Industry:literal,Status:literal,field_abcdefghijklmnopqrst:"Literal SKU",Notes:option}], ["Status"]),
          insert([{[primary]:"Padded field customer",["\\u0085Cafe\\u0301 "]:"Receipt reference",Industry:option}], [primary], ["padded"]),
          insert([{客户名称:"Initial Willow",Name:"First liaison",Industry:"Manufacturing",Status:"Contact"}], ["客户名称","Name","Industry","Status"], ["willow"]),
          insert([{客户名称:"Only the primary",Industry:null,[notes]:""}], ["Name"], ["untitled"]),
          insert([{Name:"Buyer liaison",Related:related,Notes:related}], ["Created by"]),
          insert([{[primary]:"Pine Works",Name:"Buyer liaison",Industry:"Retail"}], []),
          {kind:"update",table,updates:[{row:{batchRef:"pine"},set:{Industry:"Manufacturing"}},{row:{batchRef:"north"},set:{Industry:"Technology"}},
            {row:{batchRef:"padded"},set:{客户名称:"Returned padded customer"}},{row:{batchRef:"willow"},set:{客户名称:"Final Willow",Name:"New liaison",Industry:"Technology",Status:"Won"}},{row:{batchRef:"untitled"},set:{Name:"Returned only"}}]}
        ]});
        if (receipt.status !== "committed") throw Error(JSON.stringify(receipt));
        return {count:8};
      }
      const primary = morning.call("table.schema", {table}).table.primary;
      const receipt = morning.call("table.upsert", {table, requestID: morning.context.requestID,
        returning: {fields:["Notes", "Created at"]}, rows: [{[primary]:"松林工业",Status:"Contact",Notes:"Archived " + "A".repeat(33000)}, {[primary]:"Northstar Labs",Status:"Contact",Notes:"Archived " + "B".repeat(33000)}]});
      if (receipt.status !== "committed") throw Error(JSON.stringify(receipt));
      return {count:2};
    }`,
  };
  const installed = await api("call", { name: "plugin.install", args: { op: "install", bundle: { manifest, files: Object.fromEntries(Object.entries(scripts).map(([name, value]) => [name, Buffer.from(value).toString("base64")])) } } });
  assert.equal(installed.isError ?? false, false, JSON.stringify(installed));
  const settings = await api("settings"), config = await api("chat/config");
  const provider = { id: "ui881", name: "Issue 881 local fake", preset: "custom-responses", baseURL: `http://127.0.0.1:${fake.address().port}`, models: [{ modelID: "issue-881-model", name: "Issue 881 fake", kind: "llm", contextWindow: 32768, toolCalling: true, streaming: true }] };
  await api("modelproviders", provider);
  try {
    await api("settings", { defaultModelID: "issue-881-model" }, "PUT");
    await api("chat/config", { modelID: "issue-881-model", maxSteps: 5, timeoutSeconds: 60 }, "PUT");
    async function conversation(name, tablePath) {
      const session = await api("chat/sessions", { name });
      toolPending = { name: `${plugin}.collect`, args: { table: { path: tablePath } } };
      await api("chat/messages", { sessionID: session.id, contents: [{ type: "text", content: "Start the synthetic follow-up Run." }] });
      for (let attempt = 0; attempt < 240; attempt++) {
        const messages = await api(`chat/sessions/${session.id}/messages`);
        assert.ok(!messages.items.some(message => message.status === "failed"), JSON.stringify(messages.items));
        if (messages.items.some(message => message.status === "succeeded" && message.content === "Synthetic follow-up results are ready.")) {
          const wake = messages.items.find(message => message.senderID === "system");
          const runRecord = await api(`runs/${wake.payload.runIDs[0]}`);
          assert.equal(runRecord.status, "succeeded", JSON.stringify(runRecord));
          return { session, messages, wake, runRecord };
        }
        await new Promise(resolve => setTimeout(resolve, 100));
      }
      assert.fail(`No terminal reply in ${session.id}`);
    }
    const { session, messages, wake, runRecord } = await conversation("Quarterly follow-up", path);
    const targets = runRecord.targets.map(target => target.ref.nodeID);
    assert.ok(targets.includes(table));
    const otherTarget = targets.find(id => id !== table);
    assert.equal((await api(`workspace/files?nodeID=${otherTarget}`)).kind, "directory");
    const lookup = { name: "system.audit", args: { kind: "script_receipt", id: runRecord.scriptReceiptID } };
    const scriptReceipt = await api("call", lookup);
    assert.equal((await localAdmin("me")).data.kind, "local_admin");
    assert.equal((await localAdmin("call", lookup)).status, 404);
    assert.equal((await localAdmin(`workspace/tables/${table}/rows/query`, { fields: [], limit: 20 })).data.items.length, 12);
    const records = JSON.parse(scriptReceipt.output);
    const write = records.find(record => record.name === "table.upsert");
    const receipt = JSON.parse(write.output);
    assert.ok(receipt.detailsRef && receipt.items.every(item => item.values === undefined));
    assert.equal((await api(`workspace/writes/${receipt.requestID}`)).detailsRef, receipt.detailsRef);
    const result = { session: session.id, run: runRecord.id, table, otherTarget, originalRows: receipt.items.map(item => item.rowID), previousRow: history.items[0].rowID, requestID: receipt.requestID, scriptReceiptID: runRecord.scriptReceiptID, runStartStep: null, getRunObservation: null, wakeText: wake.content };
    for (const message of messages.items.filter(message => message.status)) {
      const blocks = await api(`chat/sessions/${session.id}/messages/${message.id}/submessages`);
      result.runStartStep ??= blocks.items.find(block => block.type === "tool" && block.data.name === `${plugin}.collect` && block.data.output?.includes(runRecord.id));
      result.getRunObservation ??= blocks.items.find(block => block.type === "tool" && block.data.name === "run.list" && JSON.parse(block.data.output ?? "{}").id === runRecord.id);
    }
    assert.deepEqual(JSON.parse(result.runStartStep.data.output), { runID: runRecord.id, summary: {} });
    assert.ok(!Object.hasOwn(JSON.parse(result.getRunObservation.data.output), "originKind"));
    assert.equal(new Set(result.originalRows).size, 2);
    async function originalFields() {
      const created = await api("workspace/tables", { name: "Original fields", path: originalPath, fields: [
        { name: "客户名称", kind: "text", primary: true }, ...["Name", "Notes", "Café", "field_abcdefghijklmnopqrst", "Industry"].map(name => ({ name, kind: "text" })), { name: "Created by", kind: "createdBy" },
        { name: "Status", kind: "select", config: { options: ["Contact", "Won", "opt_abcdefghijklmnopqrst"].map(name => ({ name, color: "blue" })) } },
      ] });
      const table = created.items[0].nodeID;
      const definition = await api(`workspace/tables/${table}`);
      await api(`workspace/tables/${table}/fields`, { ifDefinitionETag: definition.definitionETag, field: { name: "Related", kind: "relation", config: { table } } });
      const partner = await api(`workspace/tables/${table}/rows`, {rows:[{客户名称:"Existing partner"}]});
      const { session, runRecord } = await conversation("Original values", originalPath);
      const tree = await api("call", { name: "system.audit", args: { kind: "script_receipt", id: runRecord.scriptReceiptID } });
      const batch = JSON.parse(JSON.parse(tree.output).find(record => record.name === "table.batch").output);
      assert.equal(batch.status, "committed");
      const inserted = batch.items.filter(item => item.action === "insert");
      const fields = Object.fromEntries(definition.fields.map(field => [field.name, field.id]));
      const options = Object.fromEntries(definition.fields.find(field => field.name === "Status").config.options.map(option => [option.name, option.id]));
      const principal = inserted[6].values[fields["Created by"]];
      assert.ok(principal);
      assert.deepEqual(inserted.slice(0, 2).map(item => item.values[fields.Industry]), ["Manufacturing", "Technology"]);
      return { session: session.id, table, rows: inserted.map(item => item.rowID), related: partner.items[0].rowID, principal, fields, options };
    }
    result.attribution = await originalFields();
    assert.equal(result.attribution.rows.length, 8);
    await writeFile(process.env.ASSISTANT_FIXTURE_OUT, JSON.stringify(result, null, 2) + "\n");
  } finally {
    await api("chat/config", config, "PUT");
    await api("settings", { defaultModelID: settings.defaultModelID }, "PUT");
    await api("modelproviders/ui881", undefined, "DELETE");
  }
} finally {
  fake.closeAllConnections();
  fake.close();
}
