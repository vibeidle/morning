package main

import (
	"fmt"
	"strings"
)

func renderPythonSharedCore(name, tier string) string {
	return `import base64
import hashlib
import json
import sys

CHANNEL_NAME = ` + fmt.Sprintf("%q", name) + `
TIER = ` + fmt.Sprintf("%q", tier) + `


def log(msg):
    sys.stderr.write(f"[{CHANNEL_NAME}] {msg}\n")
    sys.stderr.flush()


def filter_hash(flt):
    canonical = json.dumps(flt or {}, sort_keys=True, separators=(",", ":"), ensure_ascii=False)
    return hashlib.sha256(canonical.encode("utf-8")).hexdigest()


class CursorPager:
    """Keyset cursor pager with canonical FilterHash scope binding."""

    def __init__(self, items, key_fn):
        self.items = sorted(items, key=key_fn)
        self.key_fn = key_fn

    def _encode(self, scope, pos):
        raw = json.dumps({"v": 1, "scope": scope, "position": pos}, separators=(",", ":")).encode()
        return base64.urlsafe_b64encode(raw).decode().rstrip("=")

    def _decode(self, token, scope):
        if len(token) > 4096:
            raise ValueError("Cursor exceeds 4096 bytes.")
        pad = "=" * (-len(token) % 4)
        obj = json.loads(base64.urlsafe_b64decode((token + pad).encode()).decode())
        if not isinstance(obj, dict) or obj.get("v") != 1 or obj.get("scope") != scope or not isinstance(obj.get("position"), str):
            raise ValueError("Cursor belongs to another query.")
        return obj["position"]

    def page(self, query, scope):
        after = query.get("after") or ""
        before = query.get("before") or ""
        limit = query.get("limit") or 100
        if not isinstance(limit, int) or limit < 1 or limit > 500 or (after and before) or after == "END":
            raise ValueError("Invalid pagination arguments.")
        begin, end = 0, len(self.items)
        if after:
            pos = self._decode(after, scope)
            while begin < end and self.key_fn(self.items[begin]) <= pos:
                begin += 1
        if before and before != "END":
            pos = self._decode(before, scope)
            while end > begin and self.key_fn(self.items[end - 1]) >= pos:
                end -= 1
        window = self.items[begin:end]
        if before:
            page_items = window[-limit:]
            has_more_before = len(window) > limit
            has_more_after = end < len(self.items)
        else:
            page_items = window[:limit]
            has_more_before = begin > 0
            has_more_after = len(window) > limit
        pag = {
            "has_more_before": has_more_before,
            "has_more_after": has_more_after,
        }
        if has_more_before and page_items:
            pag["before_cursor"] = self._encode(scope, self.key_fn(page_items[0]))
        if has_more_after and page_items:
            pag["after_cursor"] = self._encode(scope, self.key_fn(page_items[-1]))
        return {"items": page_items, "pagination": pag, "total": len(self.items)}


SESSIONS = [
    {"id": "sess-1", "type": "direct", "name": "Alice", "contactID": "c-1", "content": "Hello from morning", "lastMessageTime": "2026-01-01T00:00:00Z"},
    {"id": "sess-2", "type": "group", "name": "Team", "groupID": "g-1", "content": "Welcome", "lastMessageTime": "2026-01-01T00:01:00Z"},
]
MESSAGES = {
    "sess-1": [{"id": "m-1", "sessionID": "sess-1", "senderID": "c-1", "senderName": "Alice", "type": "text", "content": "Hello from morning", "time": "2026-01-01T00:00:00Z"}],
    "sess-2": [{"id": "m-2", "sessionID": "sess-2", "senderID": "c-1", "senderName": "Alice", "type": "text", "content": "Welcome", "time": "2026-01-01T00:01:00Z"}],
}
CONTACTS = {"c-1": {"id": "c-1", "name": "Alice", "displayName": "Alice", "isContact": True}}
GROUPS = {"g-1": {"id": "g-1", "name": "Team", "displayName": "Team", "members": [{"contactID": "c-1", "name": "Alice", "displayName": "Alice"}]}}


def declared_tools():
    tools = [{"name": "channel.info"}, {"name": "message.send"}]
    if TIER in ("t2", "t3"):
        tools.extend([
            {"name": "session.list", "inputSchema": {"type": "object", "properties": {"filter": {"type": "object", "properties": {"contactID": {"type": "string", "minLength": 1}, "groupID": {"type": "string", "minLength": 1}}, "additionalProperties": False}}}},
            {"name": "session.get"},
            {"name": "message.list"},
            {"name": "message.get"},
        ])
    if TIER == "t3":
        tools.extend([{"name": "contact.get"}, {"name": "group.get"}, {"name": "sync.pull"}])
    return tools


def handle_tool(params, emit):
    name = params.get("name", "")
    args = params.get("arguments") or {}
    if name == "channel.info":
        return {"data": {"displayName": CHANNEL_NAME, "selfID": "self-1"}}
    if name == "message.send":
        sid = args.get("sessionID", "sess-1")
        return {"data": {"messages": [{"id": "m-sent-1", "sessionID": sid, "senderID": "self-1", "isSelf": True, "type": "text", "content": "sent", "time": "2026-01-01T00:02:00Z"}]}}
    if name == "session.list" and TIER in ("t2", "t3"):
        flt = args.get("filter") or {}
        if not isinstance(flt, dict):
            raise ValueError("Invalid filter.")
        rows = [s for s in SESSIONS if (not flt.get("contactID") or s.get("contactID") == flt["contactID"]) and (not flt.get("groupID") or s.get("groupID") == flt["groupID"])]
        scope = "sessions:v1:" + filter_hash(flt)
        return {"data": CursorPager(rows, lambda r: r["id"]).page(args, scope)}
    if name == "session.get" and TIER in ("t2", "t3"):
        for s in SESSIONS:
            if s["id"] == args.get("sessionID"):
                return {"data": s}
        return None
    if name == "message.list" and TIER in ("t2", "t3"):
        sid = args.get("sessionID", "")
        scope = f"messages:v1:{sid}:" + filter_hash({"type": args.get("type"), "senderID": args.get("senderID")})
        return {"data": CursorPager(MESSAGES.get(sid, []), lambda m: m["id"]).page(args, scope)}
    if name == "message.get" and TIER in ("t2", "t3"):
        for m in MESSAGES.get(args.get("sessionID", ""), []):
            if m["id"] == args.get("messageID"):
                return {"data": m}
        return None
    if name == "contact.get" and TIER == "t3":
        c = CONTACTS.get(args.get("contactID", ""))
        return {"data": c} if c else None
    if name == "group.get" and TIER == "t3":
        g = GROUPS.get(args.get("groupID", ""))
        return {"data": g} if g else None
    if name == "sync.pull" and TIER == "t3":
        tok = params.get("streamToken") or params.get("callID") or "sync"
        emit({"jsonrpc": "2.0", "method": "morning/stream.chunk", "params": {"stream": tok, "id": 1, "event": "sync.header", "data": {"seq": 1}}})
        emit({"jsonrpc": "2.0", "method": "morning/stream.chunk", "params": {"stream": tok, "id": 2, "event": "sync.contact", "data": CONTACTS["c-1"]}})
        emit({"jsonrpc": "2.0", "method": "morning/stream.chunk", "params": {"stream": tok, "id": 3, "event": "sync.group", "data": GROUPS["g-1"]}})
        emit({"jsonrpc": "2.0", "method": "morning/stream.chunk", "params": {"stream": tok, "id": 4, "event": "sync.trailer", "data": {"seq": 1, "contacts": 1, "groups": 1, "memberRefs": 1}}})
        emit({"jsonrpc": "2.0", "method": "morning/stream.end", "params": {"stream": tok, "id": 5, "event": "done", "data": {}}})
        return {"streamed": True}
    return None
`
}

func renderPythonStdioScaffold(name, tier string) string {
	return `#!/usr/bin/env python3
"""morning stdio JSON-RPC 2.0 Channel scaffold (zero external dependencies)."""
` + renderPythonSharedCore(name, tier) + `

def send(msg):
    sys.stdout.write(json.dumps(msg, separators=(",", ":"), ensure_ascii=False) + "\n")
    sys.stdout.flush()


def main():
    delta_sent = False
    for raw in sys.stdin:
        line = raw.strip()
        if not line:
            continue
        msg = json.loads(line)
        if "method" not in msg:
            req_id = msg.get("id")
            if req_id == "delta-1" and "result" in msg:
                events = (msg["result"] or {}).get("events") or []
                if events and events[0].get("notification") == "conflict":
                    send({"jsonrpc": "2.0", "id": "delta-confirm", "method": "morning/events.report", "params": {"events": [{"type": "sync.delta", "data": {"seq": 2, "fullSyncRequired": True}}]}})
            continue
        req_id = msg.get("id")
        method = msg.get("method", "")
        params = msg.get("params") or {}
        if req_id is None:
            continue
        try:
            if method == "initialize":
                res = {"protocolVersion": "morning.jsonrpc.v1", "serverInfo": {"name": CHANNEL_NAME, "version": "0.1.0"}}
            elif method == "ping":
                res = {}
            elif method == "tools/list":
                res = {"tools": declared_tools()}
            elif method == "morning/channel.info":
                res = {"displayName": CHANNEL_NAME, "selfID": "self-1"}
            elif method == "tools/call":
                res = handle_tool(params, send)
                if res is None:
                    if not any(t["name"] == params.get("name") for t in declared_tools()):
                        send({"jsonrpc": "2.0", "id": req_id, "error": {"code": 404, "message": "Tool not found.", "data": {"code": "channel.tool_not_found"}}})
                    else:
                        send({"jsonrpc": "2.0", "id": req_id, "error": {"code": 404, "message": "Resource not found.", "data": {"code": "common.not_found"}}})
                    continue
                if TIER == "t3" and params.get("name") == "sync.pull" and not delta_sent:
                    delta_sent = True
                    send({"jsonrpc": "2.0", "id": req_id, "result": res})
                    send({"jsonrpc": "2.0", "id": "delta-1", "method": "morning/events.report", "params": {"events": [{"type": "sync.delta", "data": {"seq": 2, "contacts": [CONTACTS["c-1"]]}}]}})
                    continue
            else:
                send({"jsonrpc": "2.0", "id": req_id, "error": {"code": -32601, "message": "Method not found."}})
                continue
            send({"jsonrpc": "2.0", "id": req_id, "result": res})
        except ValueError as exc:
            send({"jsonrpc": "2.0", "id": req_id, "error": {"code": 400, "message": str(exc)}})
        except Exception as exc:
            log(f"error: {exc}")
            send({"jsonrpc": "2.0", "id": req_id, "error": {"code": -32603, "message": "Internal error."}})


if __name__ == "__main__":
    main()
`
}

func renderPythonWSScaffold(name, tier string) string {
	return `#!/usr/bin/env python3
"""morning Transport B (Sec-WebSocket-Protocol: morning.jsonrpc.v1) Python Channel scaffold."""
import asyncio
import inspect
import os
import urllib.error
import urllib.request
` + renderPythonSharedCore(name, tier) + `
MORNING_URL = os.environ.get("MORNING_CHANNEL_ADDRESS", "http://127.0.0.1:5031")
API_KEY = os.environ.get("MORNING_API_KEY", "")
FINGER = os.environ.get("MORNING_CHANNEL_FINGER", "` + name + `-finger-1")


class _NoRedirectHandler(urllib.request.HTTPRedirectHandler):
    """Refuse HTTP redirects so Authorization headers never leave MORNING_URL."""

    def redirect_request(self, req, fp, code, msg, headers, newurl):
        raise urllib.error.HTTPError(req.full_url, code, "Redirects are refused on authenticated Channel requests", headers, fp)


_HTTP_OPENER = urllib.request.build_opener(_NoRedirectHandler)


def http_post(path, payload, channel_id="", base_url=None, api_key=None):
    target = (base_url or MORNING_URL).rstrip("/") + path
    body = json.dumps(payload, separators=(",", ":")).encode("utf-8")
    headers = {"Content-Type": "application/json"}
    key = API_KEY if api_key is None else api_key
    if key:
        headers["Authorization"] = f"Bearer {key}"
    if channel_id:
        headers["X-Channel-ID"] = channel_id
        headers["X-Finger"] = FINGER
    req = urllib.request.Request(target, data=body, headers=headers, method="POST")
    with _HTTP_OPENER.open(req, timeout=10) as resp:
        return json.loads(resp.read().decode("utf-8"))


def register(base_url=None, api_key=None):
    env = http_post(
        "/api/channel",
        {
            "protocolVersion": 1,
            "finger": FINGER,
            "channelType": CHANNEL_NAME,
            "accountID": os.environ.get("MORNING_CHANNEL_ACCOUNT_ID", "default"),
            "displayName": CHANNEL_NAME,
        },
        base_url=base_url,
        api_key=api_key,
    )
    return env["data"]


def report_sync_delta(channel_id):
    res = http_post("/api/channel/events", {"events": [{"type": "sync.delta", "data": {"seq": 2, "contacts": [CONTACTS["c-1"]]}}]}, channel_id=channel_id)
    events = (res.get("data") or {}).get("events") or []
    if events and events[0].get("notification") == "conflict":
        http_post("/api/channel/events", {"events": [{"type": "sync.delta", "data": {"seq": 2, "fullSyncRequired": True}}]}, channel_id=channel_id)


async def heartbeat_loop(channel_id, interval_seconds):
    interval = max(1, int(interval_seconds or 30))
    while True:
        await asyncio.sleep(interval)
        await asyncio.to_thread(http_post, "/api/channel/heartbeat", {}, channel_id)


def _ws_connect_kwargs(connect_fn, headers):
    kwargs = {
        "subprotocols": ["morning.jsonrpc.v1"],
        "max_size": 4 * 1024 * 1024 + 64 * 1024,
    }
    if "additional_headers" in inspect.signature(connect_fn).parameters:
        kwargs["additional_headers"] = headers
    else:
        kwargs["extra_headers"] = headers
    return kwargs


async def run():
    import websockets  # pip install websockets
    reg = await asyncio.to_thread(register)
    channel_id = reg["channelID"]
    ws_url = MORNING_URL.rstrip("/").replace("http://", "ws://", 1).replace("https://", "wss://", 1) + "/api/channel/tunnel"
    headers = {"X-Channel-ID": channel_id, "X-Finger": FINGER}
    if API_KEY:
        headers["Authorization"] = f"Bearer {API_KEY}"
    hb = asyncio.create_task(heartbeat_loop(channel_id, reg.get("heartbeatIntervalSeconds", 30)))
    delta_sent = False
    try:
        async with websockets.connect(ws_url, **_ws_connect_kwargs(websockets.connect, headers)) as ws:
            async def send_ws(obj):
                await ws.send(json.dumps(obj, separators=(",", ":"), ensure_ascii=False))

            async for raw in ws:
                msg = json.loads(raw)
                req_id = msg.get("id")
                if req_id is None:
                    continue
                method = msg.get("method", "")
                params = msg.get("params") or {}
                try:
                    if method == "initialize":
                        result = {"protocolVersion": "morning.jsonrpc.v1", "serverInfo": {"name": CHANNEL_NAME, "version": "0.1.0"}}
                    elif method == "ping":
                        result = {}
                    elif method == "tools/list":
                        result = {"tools": declared_tools()}
                    elif method == "morning/channel.info":
                        result = {"displayName": CHANNEL_NAME, "selfID": "self-1"}
                    elif method == "morning/file.read":
                        await send_ws({"jsonrpc": "2.0", "id": req_id, "error": {"code": 404, "message": "File not found."}})
                        continue
                    elif method == "tools/call":
                        queued = []
                        result = handle_tool(params, queued.append)
                        if result is None:
                            if not any(t["name"] == params.get("name") for t in declared_tools()):
                                await send_ws({"jsonrpc": "2.0", "id": req_id, "error": {"code": 404, "message": "Tool not found.", "data": {"code": "channel.tool_not_found"}}})
                            else:
                                await send_ws({"jsonrpc": "2.0", "id": req_id, "error": {"code": 404, "message": "Resource not found.", "data": {"code": "common.not_found"}}})
                            continue
                        for item in queued:
                            await send_ws(item)
                        await send_ws({"jsonrpc": "2.0", "id": req_id, "result": result})
                        if TIER == "t3" and params.get("name") == "sync.pull" and not delta_sent:
                            delta_sent = True
                            await asyncio.to_thread(report_sync_delta, channel_id)
                        continue
                    else:
                        await send_ws({"jsonrpc": "2.0", "id": req_id, "error": {"code": -32601, "message": "Method not found."}})
                        continue
                    await send_ws({"jsonrpc": "2.0", "id": req_id, "result": result})
                except ValueError as exc:
                    await send_ws({"jsonrpc": "2.0", "id": req_id, "error": {"code": 400, "message": str(exc)}})
                except Exception as exc:
                    log(f"error: {exc}")
                    await send_ws({"jsonrpc": "2.0", "id": req_id, "error": {"code": -32603, "message": "Internal error."}})
    finally:
        hb.cancel()


if __name__ == "__main__":
    asyncio.run(run())
`
}

func renderTypeScriptPackageJSON(name, transport string) string {
	return fmt.Sprintf(`{
  "name": "%s",
  "version": "0.1.0",
  "private": true,
  "type": "module",
  "description": "morning %s Channel scaffold (Node 22+ built-in runtime)",
  "scripts": {
    "start": "node channel.ts"
  }
}
`, name, transport)
}

func renderTypeScriptSharedCore(name, tier string) string {
	return fmt.Sprintf(`import { createHash } from "node:crypto";

const CHANNEL_NAME = %q;
const TIER = %q;

function canonicalFilterHash(filter: Record<string, unknown> = {}): string {
  const keys = Object.keys(filter).sort();
  const ordered: Record<string, unknown> = {};
  for (const k of keys) ordered[k] = filter[k];
  return createHash("sha256").update(JSON.stringify(ordered)).digest("hex");
}

class CursorPager<T> {
  private readonly items: T[];
  private readonly keyFn: (item: T) => string;
  constructor(items: T[], keyFn: (item: T) => string) {
    this.items = [...items].sort((a, b) => keyFn(a).localeCompare(keyFn(b)));
    this.keyFn = keyFn;
  }
  private encode(scope: string, position: string): string {
    return Buffer.from(JSON.stringify({ v: 1, scope, position })).toString("base64url");
  }
  private decode(token: string, scope: string): string {
    if (token.length > 4096) throw new Error("Cursor exceeds 4096 bytes.");
    const parsed = JSON.parse(Buffer.from(token, "base64url").toString("utf8"));
    if (parsed?.v !== 1 || parsed?.scope !== scope || typeof parsed?.position !== "string") {
      throw new Error("Cursor belongs to another query.");
    }
    return parsed.position;
  }
  page(query: Record<string, unknown>, scope: string) {
    const after = typeof query.after === "string" ? query.after : "";
    const before = typeof query.before === "string" ? query.before : "";
    const limit = typeof query.limit === "number" ? query.limit : 100;
    if (!Number.isInteger(limit) || limit < 1 || limit > 500 || (after && before) || after === "END") {
      throw new Error("Invalid pagination arguments.");
    }
    let begin = 0;
    let end = this.items.length;
    if (after) {
      const pos = this.decode(after, scope);
      while (begin < end && this.keyFn(this.items[begin]) <= pos) begin++;
    }
    if (before && before !== "END") {
      const pos = this.decode(before, scope);
      while (end > begin && this.keyFn(this.items[end - 1]) >= pos) end--;
    }
    const window = this.items.slice(begin, end);
    const items = before ? window.slice(-limit) : window.slice(0, limit);
    const hasMoreBefore = before ? window.length > limit : begin > 0;
    const hasMoreAfter = before ? end < this.items.length : window.length > limit;
    const pagination: Record<string, unknown> = {
      has_more_before: hasMoreBefore,
      has_more_after: hasMoreAfter,
    };
    if (hasMoreBefore && items.length > 0) pagination.before_cursor = this.encode(scope, this.keyFn(items[0]));
    if (hasMoreAfter && items.length > 0) pagination.after_cursor = this.encode(scope, this.keyFn(items[items.length - 1]));
    return { items, pagination, total: this.items.length };
  }
}

const sessions = [
  { id: "sess-1", type: "direct", name: "Alice", contactID: "c-1", content: "Hello from morning", lastMessageTime: "2026-01-01T00:00:00Z" },
  { id: "sess-2", type: "group", name: "Team", groupID: "g-1", content: "Welcome", lastMessageTime: "2026-01-01T00:01:00Z" },
];
const messages: Record<string, Array<Record<string, unknown>>> = {
  "sess-1": [{ id: "m-1", sessionID: "sess-1", senderID: "c-1", senderName: "Alice", type: "text", content: "Hello from morning", time: "2026-01-01T00:00:00Z" }],
  "sess-2": [{ id: "m-2", sessionID: "sess-2", senderID: "c-1", senderName: "Alice", type: "text", content: "Welcome", time: "2026-01-01T00:01:00Z" }],
};
const contacts: Record<string, Record<string, unknown>> = {
  "c-1": { id: "c-1", name: "Alice", displayName: "Alice", isContact: true },
};
const groups: Record<string, Record<string, unknown>> = {
  "g-1": { id: "g-1", name: "Team", displayName: "Team", members: [{ contactID: "c-1", name: "Alice", displayName: "Alice" }] },
};

function declaredTools(): { name: string; inputSchema?: Record<string, unknown> }[] {
  const tools: { name: string; inputSchema?: Record<string, unknown> }[] = [{ name: "channel.info" }, { name: "message.send" }];
  if (TIER === "t2" || TIER === "t3") {
    tools.push(
      { name: "session.list", inputSchema: { type: "object", properties: { filter: { type: "object", properties: { contactID: { type: "string", minLength: 1 }, groupID: { type: "string", minLength: 1 } }, additionalProperties: false } } } },
      { name: "session.get" },
      { name: "message.list" },
      { name: "message.get" },
    );
  }
  if (TIER === "t3") {
    tools.push({ name: "contact.get" }, { name: "group.get" }, { name: "sync.pull" });
  }
  return tools;
}

function handleTool(params: Record<string, unknown>, emit: (obj: Record<string, unknown>) => void): Record<string, unknown> | null {
  const name = String(params?.name ?? "");
  const args = (params?.arguments ?? {}) as Record<string, unknown>;
  if (name === "channel.info") return { data: { displayName: CHANNEL_NAME, selfID: "self-1" } };
  if (name === "message.send") {
    const sid = typeof args.sessionID === "string" ? args.sessionID : "sess-1";
    return { data: { messages: [{ id: "m-sent-1", sessionID: sid, senderID: "self-1", isSelf: true, type: "text", content: "sent", time: "2026-01-01T00:02:00Z" }] } };
  }
  if (name === "session.list" && (TIER === "t2" || TIER === "t3")) {
    const flt = (args.filter ?? {}) as Record<string, unknown>;
    const rows = sessions.filter((s) => (!flt.contactID || s.contactID === flt.contactID) && (!flt.groupID || s.groupID === flt.groupID));
    return { data: new CursorPager(rows, (r) => r.id).page(args, "sessions:v1:" + canonicalFilterHash(flt)) };
  }
  if (name === "session.get" && (TIER === "t2" || TIER === "t3")) {
    const found = sessions.find((s) => s.id === args.sessionID);
    return found ? { data: found } : null;
  }
  if (name === "message.list" && (TIER === "t2" || TIER === "t3")) {
    const sid = String(args.sessionID ?? "");
    const scope = "messages:v1:" + sid + ":" + canonicalFilterHash({ type: args.type, senderID: args.senderID });
    return { data: new CursorPager(messages[sid] ?? [], (m) => String(m.id)).page(args, scope) };
  }
  if (name === "message.get" && (TIER === "t2" || TIER === "t3")) {
    const sid = String(args.sessionID ?? "");
    const found = (messages[sid] ?? []).find((m) => m.id === args.messageID);
    return found ? { data: found } : null;
  }
  if (name === "contact.get" && TIER === "t3") {
    const c = contacts[String(args.contactID ?? "")];
    return c ? { data: c } : null;
  }
  if (name === "group.get" && TIER === "t3") {
    const g = groups[String(args.groupID ?? "")];
    return g ? { data: g } : null;
  }
  if (name === "sync.pull" && TIER === "t3") {
    const tok = String(params.streamToken ?? params.callID ?? "sync");
    emit({ jsonrpc: "2.0", method: "morning/stream.chunk", params: { stream: tok, id: 1, event: "sync.header", data: { seq: 1 } } });
    emit({ jsonrpc: "2.0", method: "morning/stream.chunk", params: { stream: tok, id: 2, event: "sync.contact", data: contacts["c-1"] } });
    emit({ jsonrpc: "2.0", method: "morning/stream.chunk", params: { stream: tok, id: 3, event: "sync.group", data: groups["g-1"] } });
    emit({ jsonrpc: "2.0", method: "morning/stream.chunk", params: { stream: tok, id: 4, event: "sync.trailer", data: { seq: 1, contacts: 1, groups: 1, memberRefs: 1 } } });
    emit({ jsonrpc: "2.0", method: "morning/stream.end", params: { stream: tok, id: 5, event: "done", data: {} } });
    return { streamed: true };
  }
  return null;
}
`, name, tier)
}

func renderTypeScriptStdioScaffold(name, tier string) string {
	return `// morning stdio JSON-RPC 2.0 TypeScript Channel scaffold (` + strings.ToUpper(tier) + `).
import { createInterface } from "node:readline";
` + renderTypeScriptSharedCore(name, tier) + `
console.log = (...args: unknown[]) => console.error(...args);

function send(msg: Record<string, unknown>): void {
  process.stdout.write(JSON.stringify(msg) + "\n");
}

let deltaSent = false;
const rl = createInterface({ input: process.stdin, crlfDelay: Infinity });
rl.on("line", (raw) => {
  const line = raw.trim();
  if (!line) return;
  const msg = JSON.parse(line);
  if (msg.method === undefined) {
    if (msg.id === "delta-1" && msg.result?.events?.[0]?.notification === "conflict") {
      send({ jsonrpc: "2.0", id: "delta-confirm", method: "morning/events.report", params: { events: [{ type: "sync.delta", data: { seq: 2, fullSyncRequired: true } }] } });
    }
    return;
  }
  if (msg.id === undefined || msg.id === null) return;
  try {
    if (msg.method === "initialize") {
      send({ jsonrpc: "2.0", id: msg.id, result: { protocolVersion: "morning.jsonrpc.v1", serverInfo: { name: CHANNEL_NAME, version: "0.1.0" } } });
    } else if (msg.method === "ping") {
      send({ jsonrpc: "2.0", id: msg.id, result: {} });
    } else if (msg.method === "morning/channel.info") {
      send({ jsonrpc: "2.0", id: msg.id, result: { displayName: CHANNEL_NAME, selfID: "self-1" } });
    } else if (msg.method === "tools/list") {
      send({ jsonrpc: "2.0", id: msg.id, result: { tools: declaredTools() } });
    } else if (msg.method === "tools/call") {
      const res = handleTool(msg.params ?? {}, send);
      if (res === null) {
        if (!declaredTools().some((t) => t.name === msg.params?.name)) {
          send({ jsonrpc: "2.0", id: msg.id, error: { code: 404, message: "Tool not found.", data: { code: "channel.tool_not_found" } } });
        } else {
          send({ jsonrpc: "2.0", id: msg.id, error: { code: 404, message: "Resource not found.", data: { code: "common.not_found" } } });
        }
        return;
      }
      send({ jsonrpc: "2.0", id: msg.id, result: res });
      if (TIER === "t3" && msg.params?.name === "sync.pull" && !deltaSent) {
        deltaSent = true;
        send({ jsonrpc: "2.0", id: "delta-1", method: "morning/events.report", params: { events: [{ type: "sync.delta", data: { seq: 2, contacts: [contacts["c-1"]] } }] } });
      }
    } else {
      send({ jsonrpc: "2.0", id: msg.id, error: { code: -32601, message: "Method not found." } });
    }
  } catch (err) {
    send({ jsonrpc: "2.0", id: msg.id, error: { code: 400, message: err instanceof Error ? err.message : "Bad request." } });
  }
});
`
}

func renderTypeScriptWSScaffold(name, tier string) string {
	return `// morning Transport B (Sec-WebSocket-Protocol: morning.jsonrpc.v1) TypeScript Channel scaffold (` + strings.ToUpper(tier) + `).
` + renderTypeScriptSharedCore(name, tier) + `
const MORNING_URL = (process.env.MORNING_CHANNEL_ADDRESS || "http://127.0.0.1:5031").replace(/\/$/, "");
const API_KEY = process.env.MORNING_API_KEY || "";
const FINGER = process.env.MORNING_CHANNEL_FINGER || "` + name + `-finger-1";

async function httpPost(path: string, body: Record<string, unknown>, channelID = "") {
  const headers: Record<string, string> = { "Content-Type": "application/json" };
  if (API_KEY) headers.Authorization = "Bearer " + API_KEY;
  if (channelID) {
    headers["X-Channel-ID"] = channelID;
    headers["X-Finger"] = FINGER;
  }
  const resp = await fetch(MORNING_URL + path, {
    method: "POST",
    headers,
    body: JSON.stringify(body),
    redirect: "error",
  });
  if (!resp.ok) throw new Error("HTTP " + resp.status + " on " + path);
  return resp.json() as Promise<Record<string, unknown>>;
}

async function main() {
  const regEnv = await httpPost("/api/channel", {
    protocolVersion: 1,
    finger: FINGER,
    channelType: CHANNEL_NAME,
    accountID: process.env.MORNING_CHANNEL_ACCOUNT_ID || "default",
    displayName: CHANNEL_NAME,
  });
  const reg = regEnv.data as Record<string, unknown>;
  const channelID = String(reg.channelID);
  const hbMs = Math.max(1000, Number(reg.heartbeatIntervalSeconds || 30) * 1000);
  const timer = setInterval(() => {
    void httpPost("/api/channel/heartbeat", {}, channelID).catch((e) => console.error(e));
  }, hbMs);

  const wsUrl = MORNING_URL.replace(/^http:\/\//, "ws://").replace(/^https:\/\//, "wss://") + "/api/channel/tunnel";
  const headers: Record<string, string> = { "X-Channel-ID": channelID, "X-Finger": FINGER };
  if (API_KEY) headers.Authorization = "Bearer " + API_KEY;

  const WS = WebSocket as unknown as new (url: string, init: { protocols: string[]; headers: Record<string, string> }) => WebSocket;
  const ws = new WS(wsUrl, { protocols: ["morning.jsonrpc.v1"], headers });
  let deltaSent = false;
  const send = (obj: Record<string, unknown>) => ws.send(JSON.stringify(obj));

  ws.addEventListener("close", () => {
    clearInterval(timer);
    process.exit(0);
  });

  ws.addEventListener("message", async (ev) => {
    const msg = JSON.parse(String(ev.data));
    if (msg.id === undefined || msg.id === null) return;
    try {
      if (msg.method === "initialize") {
        send({ jsonrpc: "2.0", id: msg.id, result: { protocolVersion: "morning.jsonrpc.v1", serverInfo: { name: CHANNEL_NAME, version: "0.1.0" } } });
      } else if (msg.method === "ping") {
        send({ jsonrpc: "2.0", id: msg.id, result: {} });
      } else if (msg.method === "morning/channel.info") {
        send({ jsonrpc: "2.0", id: msg.id, result: { displayName: CHANNEL_NAME, selfID: "self-1" } });
      } else if (msg.method === "tools/list") {
        send({ jsonrpc: "2.0", id: msg.id, result: { tools: declaredTools() } });
      } else if (msg.method === "morning/file.read") {
        send({ jsonrpc: "2.0", id: msg.id, error: { code: 404, message: "File not found." } });
      } else if (msg.method === "tools/call") {
        const res = handleTool(msg.params ?? {}, send);
        if (res === null) {
          if (!declaredTools().some((t) => t.name === msg.params?.name)) {
            send({ jsonrpc: "2.0", id: msg.id, error: { code: 404, message: "Tool not found.", data: { code: "channel.tool_not_found" } } });
          } else {
            send({ jsonrpc: "2.0", id: msg.id, error: { code: 404, message: "Resource not found.", data: { code: "common.not_found" } } });
          }
          return;
        }
        send({ jsonrpc: "2.0", id: msg.id, result: res });
        if (TIER === "t3" && msg.params?.name === "sync.pull" && !deltaSent) {
          deltaSent = true;
          const evRes = await httpPost("/api/channel/events", { events: [{ type: "sync.delta", data: { seq: 2, contacts: [contacts["c-1"]] } }] }, channelID);
          const list = ((evRes.data as Record<string, unknown>)?.events ?? []) as Array<{ notification?: string }>;
          if (list[0]?.notification === "conflict") {
            await httpPost("/api/channel/events", { events: [{ type: "sync.delta", data: { seq: 2, fullSyncRequired: true } }] }, channelID);
          }
        }
      } else {
        send({ jsonrpc: "2.0", id: msg.id, error: { code: -32601, message: "Method not found." } });
      }
    } catch (err) {
      send({ jsonrpc: "2.0", id: msg.id, error: { code: 400, message: err instanceof Error ? err.message : "Bad request." } });
    }
  });
}

void main();
`
}

func renderGoYamuxMod(name string) string {
	return fmt.Sprintf(`module %s

go 1.27

require github.com/vibeidle/morning v0.0.0
`, name)
}

func renderGoWSMod(name string) string {
	return fmt.Sprintf(`module %s

go 1.27

require github.com/coder/websocket v1.8.15
`, name)
}

func renderGoYamuxScaffold(name, tier string) string {
	return fmt.Sprintf(`package main

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"os"
	"os/signal"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/vibeidle/morning/pkg/channel"
	"github.com/vibeidle/morning/pkg/channel/model"
	"github.com/vibeidle/morning/pkg/errors"
)

const (
	channelName = %q
	tier        = %q
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	accountID := os.Getenv("MORNING_CHANNEL_ACCOUNT_ID")
	if accountID == "" {
		accountID = "default"
	}
	info := model.Info{
		ChannelType: channelName,
		AccountID:   accountID,
		DisplayName: channelName,
		SelfID:      "self-1",
	}
	svc, err := channel.New(channel.Config{
		MorningURL: os.Getenv("MORNING_CHANNEL_ADDRESS"),
		Key:        os.Getenv("MORNING_API_KEY"),
		Info:       info,
	})
	if err != nil {
		_ = channel.WriteExitError(os.Stderr, err)
		os.Exit(1)
	}

	ts1 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	ts2 := time.Date(2026, 1, 1, 0, 1, 0, 0, time.UTC)
	sessions := []model.Session{
		{ID: "sess-1", Name: "Alice", ContactID: "c-1", Content: "Hello from morning", LastMessageTime: ts1},
		{ID: "sess-2", Name: "Team", GroupID: "g-1", Content: "Welcome", LastMessageTime: ts2},
	}
	messages := map[string][]model.Message{
		"sess-1": {{ID: "m-1", SessionID: "sess-1", SenderID: "c-1", SenderName: "Alice", Type: "text", Content: "Hello from morning", Time: ts1}},
		"sess-2": {{ID: "m-2", SessionID: "sess-2", SenderID: "c-1", SenderName: "Alice", Type: "text", Content: "Welcome", Time: ts2}},
	}
	contacts := map[string]model.Contact{
		"c-1": {ID: "c-1", Name: "Alice", DisplayName: "Alice", IsContact: true},
	}
	groups := map[string]model.Group{
		"g-1": {ID: "g-1", Name: "Team", DisplayName: "Team", Members: []model.GroupMember{{ContactID: "c-1", Name: "Alice", DisplayName: "Alice"}}},
	}

	must := func(err error) {
		if err != nil {
			_ = channel.WriteExitError(os.Stderr, err)
			os.Exit(1)
		}
	}

	must(svc.Handle(model.ToolChannelInfo, func(_ context.Context, call *channel.Call) error {
		return call.JSON(map[string]any{"displayName": info.DisplayName, "selfID": info.SelfID})
	}))
	must(svc.Handle(model.ToolMessageSend, func(_ context.Context, call *channel.Call) error {
		var req struct {
			SessionID string `+"`json:\"sessionID\"`"+`
		}
		_ = json.Unmarshal(call.Arguments, &req)
		if req.SessionID == "" {
			req.SessionID = "sess-1"
		}
		return call.JSON(model.SendResult{
			Messages: []model.Message{{ID: "m-sent-1", SessionID: req.SessionID, SenderID: "self-1", IsSelf: true, Type: "text", Content: "sent", Time: ts2}},
		})
	}))

	if tier == "t2" || tier == "t3" {
		sessionSpec, _ := model.StandardTool(model.ToolSessionList)
		sessionSpec.InputSchema = jsontext.Value(`+"`"+`{"type":"object","properties":{"filter":{"type":"object","properties":{"contactID":{"type":"string","minLength":1},"groupID":{"type":"string","minLength":1}},"additionalProperties":false}}}`+"`"+`)
		must(svc.Tool(sessionSpec, func(_ context.Context, call *channel.Call) error {
			var q model.PageQuery
			if err := json.Unmarshal(call.Arguments, &q); err != nil {
				return errors.ErrInvalidArgument
			}
			var flt struct {
				ContactID string `+"`json:\"contactID\"`"+`
				GroupID   string `+"`json:\"groupID\"`"+`
			}
			if len(q.Filter) > 0 {
				if err := json.Unmarshal(q.Filter, &flt); err != nil {
					return errors.ErrInvalidArgument
				}
			}
			var rows []model.Session
			for _, s := range sessions {
				if (flt.ContactID == "" || s.ContactID == flt.ContactID) && (flt.GroupID == "" || s.GroupID == flt.GroupID) {
					rows = append(rows, s)
				}
			}
			hash, err := q.FilterHash()
			if err != nil {
				return err
			}
			page, err := channel.Page(rows, q, "sessions:v1:"+hash, func(s model.Session) string { return s.ID }, 0)
			if err != nil {
				return err
			}
			return call.JSON(page)
		}))
		must(svc.Handle(model.ToolSessionGet, func(_ context.Context, call *channel.Call) error {
			var req struct {
				SessionID string `+"`json:\"sessionID\"`"+`
			}
			if err := json.Unmarshal(call.Arguments, &req); err != nil {
				return errors.ErrInvalidArgument
			}
			for _, s := range sessions {
				if s.ID == req.SessionID {
					return call.JSON(s)
				}
			}
			return errors.ErrNotFound
		}))
		must(svc.Handle(model.ToolMessageList, func(_ context.Context, call *channel.Call) error {
			var req model.MessageQuery
			if err := json.Unmarshal(call.Arguments, &req); err != nil {
				return errors.ErrInvalidArgument
			}
			q := model.PageQuery{After: req.After, Before: req.Before, Limit: req.Limit}
			page, err := channel.Page(messages[req.SessionID], q, "messages:v1:"+req.SessionID, func(m model.Message) string { return m.ID }, 0)
			if err != nil {
				return err
			}
			return call.JSON(page)
		}))
		must(svc.Handle(model.ToolMessageGet, func(_ context.Context, call *channel.Call) error {
			var req struct {
				SessionID string `+"`json:\"sessionID\"`"+`
				MessageID string `+"`json:\"messageID\"`"+`
			}
			if err := json.Unmarshal(call.Arguments, &req); err != nil {
				return errors.ErrInvalidArgument
			}
			for _, m := range messages[req.SessionID] {
				if m.ID == req.MessageID {
					return call.JSON(m)
				}
			}
			return errors.ErrNotFound
		}))
	}

	if tier == "t3" {
		var deltaSent atomic.Bool
		must(svc.Handle(model.ToolContactGet, func(_ context.Context, call *channel.Call) error {
			var req struct {
				ContactID string `+"`json:\"contactID\"`"+`
			}
			if err := json.Unmarshal(call.Arguments, &req); err != nil {
				return errors.ErrInvalidArgument
			}
			c, ok := contacts[req.ContactID]
			if !ok {
				return errors.ErrNotFound
			}
			return call.JSON(c)
		}))
		must(svc.Handle(model.ToolGroupGet, func(_ context.Context, call *channel.Call) error {
			var req struct {
				GroupID string `+"`json:\"groupID\"`"+`
			}
			if err := json.Unmarshal(call.Arguments, &req); err != nil {
				return errors.ErrInvalidArgument
			}
			g, ok := groups[req.GroupID]
			if !ok {
				return errors.ErrNotFound
			}
			return call.JSON(g)
		}))
		must(svc.Handle(model.ToolSyncPull, func(callCtx context.Context, call *channel.Call) error {
			sse, err := call.SSE()
			if err != nil {
				return err
			}
			defer sse.Close()
			if err := sse.Event("sync.header", map[string]any{"seq": 1}); err != nil {
				return err
			}
			if err := sse.Event("sync.contact", contacts["c-1"]); err != nil {
				return err
			}
			if err := sse.Event("sync.group", groups["g-1"]); err != nil {
				return err
			}
			if err := sse.Event("sync.trailer", map[string]any{"seq": 1, "contacts": 1, "groups": 1, "memberRefs": 1}); err != nil {
				return err
			}
			if err := sse.Done(map[string]any{}); err != nil {
				return err
			}
			if deltaSent.CompareAndSwap(false, true) {
				go func() {
					res, repErr := svc.ReportSyncDelta(ctx, model.SyncDelta{Seq: 2, Contacts: []model.Contact{contacts["c-1"]}})
					if repErr == nil && res == "conflict" {
						_, _ = svc.ReportSyncDelta(ctx, model.SyncDelta{Seq: 2, FullSyncRequired: true})
					}
				}()
			}
			return nil
		}))
	}

	if err := svc.Run(ctx); err != nil {
		_ = channel.WriteExitError(os.Stderr, err)
		os.Exit(1)
	}
}
`, name, tier)
}

func renderGoJSONRPCCore(name, tier string) string {
	return fmt.Sprintf(`const (
	channelName = %q
	tier        = %q
)

type rpcEnvelope struct {
	JSONRPC string         `+"`json:\"jsonrpc\"`"+`
	ID      jsontext.Value `+"`json:\"id,omitzero\"`"+`
	Method  string         `+"`json:\"method,omitempty\"`"+`
	Params  jsontext.Value `+"`json:\"params,omitzero\"`"+`
	Result  jsontext.Value `+"`json:\"result,omitzero\"`"+`
	Error   *rpcError      `+"`json:\"error,omitempty\"`"+`
}

type rpcError struct {
	Code    int    `+"`json:\"code\"`"+`
	Message string `+"`json:\"message\"`"+`
	Data    any    `+"`json:\"data,omitempty\"`"+`
}

type sampleSession struct {
	ID              string `+"`json:\"id\"`"+`
	Type            string `+"`json:\"type\"`"+`
	Name            string `+"`json:\"name\"`"+`
	ContactID       string `+"`json:\"contactID,omitempty\"`"+`
	GroupID         string `+"`json:\"groupID,omitempty\"`"+`
	Content         string `+"`json:\"content\"`"+`
	LastMessageTime string `+"`json:\"lastMessageTime\"`"+`
}

type sampleMessage struct {
	ID         string `+"`json:\"id\"`"+`
	SessionID  string `+"`json:\"sessionID\"`"+`
	SenderID   string `+"`json:\"senderID\"`"+`
	SenderName string `+"`json:\"senderName,omitempty\"`"+`
	IsSelf     bool   `+"`json:\"isSelf,omitempty\"`"+`
	Type       string `+"`json:\"type\"`"+`
	Content    string `+"`json:\"content\"`"+`
	Time       string `+"`json:\"time\"`"+`
}

type sampleContact struct {
	ID          string `+"`json:\"id\"`"+`
	Name        string `+"`json:\"name\"`"+`
	DisplayName string `+"`json:\"displayName\"`"+`
	IsContact   bool   `+"`json:\"isContact\"`"+`
}

type sampleGroup struct {
	ID          string           `+"`json:\"id\"`"+`
	Name        string           `+"`json:\"name\"`"+`
	DisplayName string           `+"`json:\"displayName\"`"+`
	Members     []map[string]any `+"`json:\"members\"`"+`
}

var (
	sampleSessions = []sampleSession{
		{ID: "sess-1", Type: "direct", Name: "Alice", ContactID: "c-1", Content: "Hello from morning", LastMessageTime: "2026-01-01T00:00:00Z"},
		{ID: "sess-2", Type: "group", Name: "Team", GroupID: "g-1", Content: "Welcome", LastMessageTime: "2026-01-01T00:01:00Z"},
	}
	sampleMessages = map[string][]sampleMessage{
		"sess-1": {{ID: "m-1", SessionID: "sess-1", SenderID: "c-1", SenderName: "Alice", Type: "text", Content: "Hello from morning", Time: "2026-01-01T00:00:00Z"}},
		"sess-2": {{ID: "m-2", SessionID: "sess-2", SenderID: "c-1", SenderName: "Alice", Type: "text", Content: "Welcome", Time: "2026-01-01T00:01:00Z"}},
	}
	sampleContacts = map[string]sampleContact{
		"c-1": {ID: "c-1", Name: "Alice", DisplayName: "Alice", IsContact: true},
	}
	sampleGroups = map[string]sampleGroup{
		"g-1": {ID: "g-1", Name: "Team", DisplayName: "Team", Members: []map[string]any{{"contactID": "c-1", "name": "Alice", "displayName": "Alice"}}},
	}
)

func canonicalFilterHash(m map[string]any) string {
	if len(m) == 0 {
		sum := sha256.Sum256([]byte("{}"))
		return hex.EncodeToString(sum[:])
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	var b strings.Builder
	b.WriteByte('{')
	for i, k := range keys {
		if i > 0 {
			b.WriteByte(',')
		}
		kb, _ := json.Marshal(k)
		vb, _ := json.Marshal(m[k])
		b.Write(kb)
		b.WriteByte(':')
		b.Write(vb)
	}
	b.WriteByte('}')
	sum := sha256.Sum256([]byte(b.String()))
	return hex.EncodeToString(sum[:])
}

func encodeCursor(scope, pos string) string {
	raw, _ := json.Marshal(map[string]any{"v": 1, "scope": scope, "position": pos})
	return base64.RawURLEncoding.EncodeToString(raw)
}

func decodeCursor(token, scope string) (string, error) {
	if len(token) > 4096 {
		return "", fmt.Errorf("cursor exceeds 4096 bytes")
	}
	raw, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil {
		return "", fmt.Errorf("invalid cursor")
	}
	var c struct {
		V        int    `+"`json:\"v\"`"+`
		Scope    string `+"`json:\"scope\"`"+`
		Position string `+"`json:\"position\"`"+`
	}
	if err := json.Unmarshal(raw, &c); err != nil || c.V != 1 || c.Scope != scope || c.Position == "" {
		return "", fmt.Errorf("cursor belongs to another query")
	}
	return c.Position, nil
}

func paginate[T any](items []T, after, before string, limit int, scope string, keyFn func(T) string) (map[string]any, error) {
	if limit == 0 {
		limit = 100
	}
	if limit < 1 || limit > 500 || (after != "" && before != "") || after == "END" {
		return nil, fmt.Errorf("invalid pagination arguments")
	}
	sorted := slices.Clone(items)
	slices.SortFunc(sorted, func(a, b T) int { return strings.Compare(keyFn(a), keyFn(b)) })
	begin, end := 0, len(sorted)
	if after != "" {
		pos, err := decodeCursor(after, scope)
		if err != nil {
			return nil, err
		}
		for begin < end && keyFn(sorted[begin]) <= pos {
			begin++
		}
	}
	if before != "" && before != "END" {
		pos, err := decodeCursor(before, scope)
		if err != nil {
			return nil, err
		}
		for end > begin && keyFn(sorted[end-1]) >= pos {
			end--
		}
	}
	window := sorted[begin:end]
	var pageItems []T
	var hasMoreBefore, hasMoreAfter bool
	if before != "" {
		start := max(0, len(window)-limit)
		pageItems = window[start:]
		hasMoreBefore = len(window) > limit
		hasMoreAfter = end < len(sorted)
	} else {
		n := min(len(window), limit)
		pageItems = window[:n]
		hasMoreBefore = begin > 0
		hasMoreAfter = len(window) > limit
	}
	if pageItems == nil {
		pageItems = []T{}
	}
	pag := map[string]any{
		"has_more_before": hasMoreBefore,
		"has_more_after":  hasMoreAfter,
	}
	if hasMoreBefore && len(pageItems) > 0 {
		pag["before_cursor"] = encodeCursor(scope, keyFn(pageItems[0]))
	}
	if hasMoreAfter && len(pageItems) > 0 {
		pag["after_cursor"] = encodeCursor(scope, keyFn(pageItems[len(pageItems)-1]))
	}
	return map[string]any{"items": pageItems, "pagination": pag, "total": len(sorted)}, nil
}

func declaredTools() []map[string]any {
	tools := []map[string]any{{"name": "channel.info"}, {"name": "message.send"}}
	if tier == "t2" || tier == "t3" {
		tools = append(tools,
			map[string]any{
				"name": "session.list",
				"inputSchema": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"filter": map[string]any{
							"type": "object",
							"properties": map[string]any{
								"contactID": map[string]any{"type": "string", "minLength": 1},
								"groupID":   map[string]any{"type": "string", "minLength": 1},
							},
							"additionalProperties": false,
						},
					},
				},
			},
			map[string]any{"name": "session.get"},
			map[string]any{"name": "message.list"},
			map[string]any{"name": "message.get"},
		)
	}
	if tier == "t3" {
		tools = append(tools,
			map[string]any{"name": "contact.get"},
			map[string]any{"name": "group.get"},
			map[string]any{"name": "sync.pull"},
		)
	}
	return tools
}

func handleRPC(method string, rawParams jsontext.Value, emit func(any)) (any, *rpcError, bool) {
	switch method {
	case "initialize":
		return map[string]any{"protocolVersion": "morning.jsonrpc.v1", "serverInfo": map[string]any{"name": channelName, "version": "0.1.0"}}, nil, false
	case "ping":
		return map[string]any{}, nil, false
	case "tools/list":
		return map[string]any{"tools": declaredTools()}, nil, false
	case "morning/channel.info":
		return map[string]any{"displayName": channelName, "selfID": "self-1"}, nil, false
	case "morning/file.read":
		return nil, &rpcError{Code: 404, Message: "File not found."}, false
	case "tools/call":
		var req struct {
			CallID      string         `+"`json:\"callID\"`"+`
			Name        string         `+"`json:\"name\"`"+`
			Arguments   jsontext.Value `+"`json:\"arguments\"`"+`
			StreamToken string         `+"`json:\"streamToken\"`"+`
		}
		if err := json.Unmarshal(rawParams, &req); err != nil {
			return nil, &rpcError{Code: 400, Message: "Invalid params."}, false
		}
		switch req.Name {
		case "channel.info":
			return map[string]any{"data": map[string]any{"displayName": channelName, "selfID": "self-1"}}, nil, false
		case "message.send":
			var a struct {
				SessionID string `+"`json:\"sessionID\"`"+`
			}
			_ = json.Unmarshal(req.Arguments, &a)
			if a.SessionID == "" {
				a.SessionID = "sess-1"
			}
			return map[string]any{"data": map[string]any{"messages": []sampleMessage{{ID: "m-sent-1", SessionID: a.SessionID, SenderID: "self-1", IsSelf: true, Type: "text", Content: "sent", Time: "2026-01-01T00:02:00Z"}}}}, nil, false
		case "session.list":
			if tier != "t2" && tier != "t3" {
				return nil, &rpcError{Code: 404, Message: "Tool not found.", Data: map[string]string{"code": "channel.tool_not_found"}}, false
			}
			var a struct {
				After  string         `+"`json:\"after\"`"+`
				Before string         `+"`json:\"before\"`"+`
				Limit  int            `+"`json:\"limit\"`"+`
				Filter map[string]any `+"`json:\"filter\"`"+`
			}
			if len(req.Arguments) > 0 && json.Unmarshal(req.Arguments, &a) != nil {
				return nil, &rpcError{Code: 400, Message: "Invalid arguments."}, false
			}
			cid, _ := a.Filter["contactID"].(string)
			gid, _ := a.Filter["groupID"].(string)
			var rows []sampleSession
			for _, s := range sampleSessions {
				if (cid == "" || s.ContactID == cid) && (gid == "" || s.GroupID == gid) {
					rows = append(rows, s)
				}
			}
			page, err := paginate(rows, a.After, a.Before, a.Limit, "sessions:v1:"+canonicalFilterHash(a.Filter), func(s sampleSession) string { return s.ID })
			if err != nil {
				return nil, &rpcError{Code: 400, Message: err.Error()}, false
			}
			return map[string]any{"data": page}, nil, false
		case "session.get":
			if tier != "t2" && tier != "t3" {
				return nil, &rpcError{Code: 404, Message: "Tool not found.", Data: map[string]string{"code": "channel.tool_not_found"}}, false
			}
			var a struct {
				SessionID string `+"`json:\"sessionID\"`"+`
			}
			_ = json.Unmarshal(req.Arguments, &a)
			for _, s := range sampleSessions {
				if s.ID == a.SessionID {
					return map[string]any{"data": s}, nil, false
				}
			}
			return nil, &rpcError{Code: 404, Message: "Session not found.", Data: map[string]string{"code": "common.not_found"}}, false
		case "message.list":
			if tier != "t2" && tier != "t3" {
				return nil, &rpcError{Code: 404, Message: "Tool not found.", Data: map[string]string{"code": "channel.tool_not_found"}}, false
			}
			var a struct {
				SessionID string `+"`json:\"sessionID\"`"+`
				After     string `+"`json:\"after\"`"+`
				Before    string `+"`json:\"before\"`"+`
				Limit     int    `+"`json:\"limit\"`"+`
			}
			if len(req.Arguments) > 0 && json.Unmarshal(req.Arguments, &a) != nil {
				return nil, &rpcError{Code: 400, Message: "Invalid arguments."}, false
			}
			page, err := paginate(sampleMessages[a.SessionID], a.After, a.Before, a.Limit, "messages:v1:"+a.SessionID, func(m sampleMessage) string { return m.ID })
			if err != nil {
				return nil, &rpcError{Code: 400, Message: err.Error()}, false
			}
			return map[string]any{"data": page}, nil, false
		case "message.get":
			if tier != "t2" && tier != "t3" {
				return nil, &rpcError{Code: 404, Message: "Tool not found.", Data: map[string]string{"code": "channel.tool_not_found"}}, false
			}
			var a struct {
				SessionID string `+"`json:\"sessionID\"`"+`
				MessageID string `+"`json:\"messageID\"`"+`
			}
			_ = json.Unmarshal(req.Arguments, &a)
			for _, m := range sampleMessages[a.SessionID] {
				if m.ID == a.MessageID {
					return map[string]any{"data": m}, nil, false
				}
			}
			return nil, &rpcError{Code: 404, Message: "Message not found.", Data: map[string]string{"code": "common.not_found"}}, false
		case "contact.get":
			if tier != "t3" {
				return nil, &rpcError{Code: 404, Message: "Tool not found.", Data: map[string]string{"code": "channel.tool_not_found"}}, false
			}
			var a struct {
				ContactID string `+"`json:\"contactID\"`"+`
			}
			_ = json.Unmarshal(req.Arguments, &a)
			c, ok := sampleContacts[a.ContactID]
			if !ok {
				return nil, &rpcError{Code: 404, Message: "Contact not found.", Data: map[string]string{"code": "common.not_found"}}, false
			}
			return map[string]any{"data": c}, nil, false
		case "group.get":
			if tier != "t3" {
				return nil, &rpcError{Code: 404, Message: "Tool not found.", Data: map[string]string{"code": "channel.tool_not_found"}}, false
			}
			var a struct {
				GroupID string `+"`json:\"groupID\"`"+`
			}
			_ = json.Unmarshal(req.Arguments, &a)
			g, ok := sampleGroups[a.GroupID]
			if !ok {
				return nil, &rpcError{Code: 404, Message: "Group not found.", Data: map[string]string{"code": "common.not_found"}}, false
			}
			return map[string]any{"data": g}, nil, false
		case "sync.pull":
			if tier != "t3" {
				return nil, &rpcError{Code: 404, Message: "Tool not found.", Data: map[string]string{"code": "channel.tool_not_found"}}, false
			}
			tok := req.StreamToken
			if tok == "" {
				tok = req.CallID
			}
			emit(map[string]any{"jsonrpc": "2.0", "method": "morning/stream.chunk", "params": map[string]any{"stream": tok, "id": 1, "event": "sync.header", "data": map[string]any{"seq": 1}}})
			emit(map[string]any{"jsonrpc": "2.0", "method": "morning/stream.chunk", "params": map[string]any{"stream": tok, "id": 2, "event": "sync.contact", "data": sampleContacts["c-1"]}})
			emit(map[string]any{"jsonrpc": "2.0", "method": "morning/stream.chunk", "params": map[string]any{"stream": tok, "id": 3, "event": "sync.group", "data": sampleGroups["g-1"]}})
			emit(map[string]any{"jsonrpc": "2.0", "method": "morning/stream.chunk", "params": map[string]any{"stream": tok, "id": 4, "event": "sync.trailer", "data": map[string]any{"seq": 1, "contacts": 1, "groups": 1, "memberRefs": 1}}})
			emit(map[string]any{"jsonrpc": "2.0", "method": "morning/stream.end", "params": map[string]any{"stream": tok, "id": 5, "event": "done", "data": map[string]any{}}})
			return map[string]any{"streamed": true}, nil, true
		default:
			return nil, &rpcError{Code: 404, Message: "Tool not found.", Data: map[string]string{"code": "channel.tool_not_found"}}, false
		}
	default:
		return nil, &rpcError{Code: -32601, Message: "Method not found."}, false
	}
}
`, name, tier)
}

func renderGoStdioScaffold(name, tier string) string {
	return `package main

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
)

` + renderGoJSONRPCCore(name, tier) + `

func sendLine(v any) {
	raw, _ := json.Marshal(v)
	_, _ = os.Stdout.Write(append(raw, '\n'))
}

func main() {
	reader := bufio.NewReaderSize(os.Stdin, 64<<10)
	deltaSent := false
	for {
		line, err := reader.ReadBytes('\n')
		if len(line) > 0 {
			trimmed := bytes.TrimSpace(line)
			if len(trimmed) > 0 {
				var msg rpcEnvelope
				if json.Unmarshal(trimmed, &msg) == nil {
					if msg.Method == "" {
						if string(msg.ID) == ` + "`\"delta-1\"`" + ` && len(msg.Result) > 0 {
							var evRes struct {
								Events []struct {
									Notification string ` + "`json:\"notification\"`" + `
								} ` + "`json:\"events\"`" + `
							}
							if json.Unmarshal(msg.Result, &evRes) == nil && len(evRes.Events) > 0 && evRes.Events[0].Notification == "conflict" {
								sendLine(map[string]any{
									"jsonrpc": "2.0",
									"id":      "delta-confirm",
									"method":  "morning/events.report",
									"params":  map[string]any{"events": []map[string]any{{"type": "sync.delta", "data": map[string]any{"seq": 2, "fullSyncRequired": true}}}},
								})
							}
						}
					} else if len(msg.ID) > 0 {
						res, rpcErr, pulledSync := handleRPC(msg.Method, msg.Params, sendLine)
						if rpcErr != nil {
							sendLine(map[string]any{"jsonrpc": "2.0", "id": msg.ID, "error": rpcErr})
						} else {
							sendLine(map[string]any{"jsonrpc": "2.0", "id": msg.ID, "result": res})
							if pulledSync && tier == "t3" && !deltaSent {
								deltaSent = true
								sendLine(map[string]any{
									"jsonrpc": "2.0",
									"id":      "delta-1",
									"method":  "morning/events.report",
									"params":  map[string]any{"events": []map[string]any{{"type": "sync.delta", "data": map[string]any{"seq": 2, "contacts": []sampleContact{sampleContacts["c-1"]}}}}},
								})
							}
						}
					}
				}
			}
		}
		if err != nil {
			if err != io.EOF {
				_, _ = fmt.Fprintf(os.Stderr, "[%s] stdin error: %v\n", channelName, err)
			}
			return
		}
	}
}
`
}

func renderGoWSScaffold(name, tier string) string {
	return `package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/coder/websocket"
)

` + renderGoJSONRPCCore(name, tier) + `

func httpPost(ctx context.Context, client *http.Client, baseURL, path, apiKey, channelID, finger string, payload any) (map[string]jsontext.Value, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(baseURL, "/")+path, bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}
	if channelID != "" {
		req.Header.Set("X-Channel-ID", channelID)
		req.Header.Set("X-Finger", finger)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d on %s", resp.StatusCode, path)
	}
	var out map[string]jsontext.Value
	_ = json.UnmarshalRead(resp.Body, &out)
	return out, nil
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	baseURL := os.Getenv("MORNING_CHANNEL_ADDRESS")
	if baseURL == "" {
		baseURL = "http://127.0.0.1:5031"
	}
	apiKey := os.Getenv("MORNING_API_KEY")
	finger := os.Getenv("MORNING_CHANNEL_FINGER")
	if finger == "" {
		finger = channelName + "-finger-1"
	}
	accountID := os.Getenv("MORNING_CHANNEL_ACCOUNT_ID")
	if accountID == "" {
		accountID = "default"
	}
	httpClient := &http.Client{
		Timeout:       10 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	regEnv, err := httpPost(ctx, httpClient, baseURL, "/api/channel", apiKey, "", "", map[string]any{
		"protocolVersion": 1,
		"finger":          finger,
		"channelType":     channelName,
		"accountID":       accountID,
		"displayName":     channelName,
	})
	if err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "[%s] register failed: %v\n", channelName, err)
		os.Exit(1)
	}
	var reg struct {
		ChannelID                string ` + "`json:\"channelID\"`" + `
		HeartbeatIntervalSeconds int    ` + "`json:\"heartbeatIntervalSeconds\"`" + `
	}
	if err := json.Unmarshal(regEnv["data"], &reg); err != nil || reg.ChannelID == "" {
		os.Exit(1)
	}
	interval := max(1, reg.HeartbeatIntervalSeconds)
	go func() {
		ticker := time.NewTicker(time.Duration(interval) * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				_, _ = httpPost(ctx, httpClient, baseURL, "/api/channel/heartbeat", apiKey, reg.ChannelID, finger, map[string]any{})
			}
		}
	}()

	wsURL := strings.TrimRight(baseURL, "/") + "/api/channel/tunnel"
	wsURL = strings.Replace(wsURL, "https://", "wss://", 1)
	wsURL = strings.Replace(wsURL, "http://", "ws://", 1)
	headers := http.Header{"X-Channel-ID": {reg.ChannelID}, "X-Finger": {finger}}
	if apiKey != "" {
		headers.Set("Authorization", "Bearer "+apiKey)
	}
	conn, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		HTTPClient:   httpClient,
		HTTPHeader:   headers,
		Subprotocols: []string{"morning.jsonrpc.v1"},
	})
	if err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "[%s] websocket dial failed: %v\n", channelName, err)
		os.Exit(1)
	}
	defer conn.Close(websocket.StatusNormalClosure, "")
	conn.SetReadLimit(4<<20 + 64<<10)

	var writeMu sync.Mutex
	sendWS := func(v any) {
		raw, _ := json.Marshal(v)
		writeMu.Lock()
		_ = conn.Write(ctx, websocket.MessageText, raw)
		writeMu.Unlock()
	}

	deltaSent := false
	for {
		_, data, err := conn.Read(ctx)
		if err != nil {
			return
		}
		var msg rpcEnvelope
		if json.Unmarshal(data, &msg) != nil || msg.Method == "" || len(msg.ID) == 0 {
			continue
		}
		res, rpcErr, pulledSync := handleRPC(msg.Method, msg.Params, sendWS)
		if rpcErr != nil {
			sendWS(map[string]any{"jsonrpc": "2.0", "id": msg.ID, "error": rpcErr})
		} else {
			sendWS(map[string]any{"jsonrpc": "2.0", "id": msg.ID, "result": res})
			if pulledSync && tier == "t3" && !deltaSent {
				deltaSent = true
				go func() {
					evRes, evErr := httpPost(ctx, httpClient, baseURL, "/api/channel/events", apiKey, reg.ChannelID, finger, map[string]any{
						"events": []map[string]any{{"type": "sync.delta", "data": map[string]any{"seq": 2, "contacts": []sampleContact{sampleContacts["c-1"]}}}},
					})
					if evErr == nil {
						var parsed struct {
							Events []struct {
								Notification string ` + "`json:\"notification\"`" + `
							} ` + "`json:\"events\"`" + `
						}
						if json.Unmarshal(evRes["data"], &parsed) == nil && len(parsed.Events) > 0 && parsed.Events[0].Notification == "conflict" {
							_, _ = httpPost(ctx, httpClient, baseURL, "/api/channel/events", apiKey, reg.ChannelID, finger, map[string]any{
								"events": []map[string]any{{"type": "sync.delta", "data": map[string]any{"seq": 2, "fullSyncRequired": true}}},
							})
						}
					}
				}()
			}
		}
	}
}
`
}
