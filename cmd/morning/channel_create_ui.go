package main

import (
	"fmt"
	"strings"
)

func renderChannelScaffoldUI(name string) string {
	return fmt.Sprintf(`<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<title>%s</title>
<style>
html,body{margin:0;height:100%%;overflow:hidden;font:14px/1.45 system-ui,-apple-system,sans-serif;background:var(--morning-background);color:var(--morning-foreground)}
mk-split-pane{height:100vh}
.side{display:flex;flex-direction:column;height:100%%;padding:10px 8px;gap:4px;background:var(--morning-muted);box-sizing:border-box}
.side-title{font-size:12px;font-weight:600;color:var(--morning-muted-foreground);padding:4px 8px}
.sess-btn{display:flex;align-items:center;gap:8px;width:100%%;padding:7px 8px;border:0;border-radius:var(--morning-radius-control);background:transparent;color:inherit;font:inherit;font-size:13px;cursor:pointer;text-align:left}
.sess-btn:hover{background:var(--morning-hover)}
.sess-btn[aria-current="true"]{background:var(--morning-selected);color:var(--morning-primary);font-weight:600}
.main{display:flex;flex-direction:column;height:100%%;min-width:0}
.head{display:flex;align-items:center;gap:8px;padding:10px 14px;border-bottom:1px solid var(--morning-border-subtle);font-weight:600}
mk-scroll-view{flex:1;min-height:0;padding:8px 0}
.msg{display:grid;grid-template-columns:32px minmax(0,1fr);gap:10px;padding:8px 14px}
.msg-meta{display:flex;align-items:baseline;gap:8px;font-size:12px}
.msg-author{font-weight:600}
.msg-time{color:var(--morning-faint)}
.foot{padding:10px 14px 12px;border-top:1px solid var(--morning-border-subtle)}
</style>
</head>
<body>
<mk-split-pane id="split" resizable sidebar-width="236px">
  <aside slot="sidebar" class="side">
    <div class="side-title">%s</div>
    <div id="sessions"></div>
  </aside>
  <main class="main" data-mk-drop-scope="main">
    <header class="head" id="room-title">Select a session</header>
    <mk-scroll-view id="messages" anchor="bottom"></mk-scroll-view>
    <div class="foot">
      <mk-composer id="composer" attachments placeholder="Write a reply..." submit-label="Send"></mk-composer>
    </div>
  </main>
</mk-split-pane>
<script type="module">
const client = window.morningKit?.client;
const live = Boolean(client?.available);
const sessionsEl = document.getElementById("sessions");
const messagesEl = document.getElementById("messages");
const titleEl = document.getElementById("room-title");
const composer = document.getElementById("composer");
const state = { sessions: [], activeID: "", messages: [] };

function renderSessions() {
  sessionsEl.replaceChildren(...state.sessions.map((s) => {
    const btn = document.createElement("button");
    btn.type = "button";
    btn.className = "sess-btn";
    btn.setAttribute("aria-current", String(s.id === state.activeID));
    const av = document.createElement("mk-avatar");
    av.name = s.name || s.id; av.seed = s.id; av.size = 22;
    btn.append(av, document.createTextNode(s.name || s.id));
    btn.addEventListener("click", () => selectSession(s.id));
    return btn;
  }));
}

function renderMessages() {
  messagesEl.replaceChildren(...state.messages.map((m) => {
    const row = document.createElement("article");
    row.className = "msg";
    row.dataset.mkKey = m.id;
    const av = document.createElement("mk-avatar");
    av.name = m.senderName || "Member"; av.seed = m.senderID || m.id; av.size = 32;
    const col = document.createElement("div");
    const meta = document.createElement("div");
    meta.className = "msg-meta";
    const who = document.createElement("span");
    who.className = "msg-author"; who.textContent = m.senderName || "Member";
    const tm = document.createElement("mk-time");
    tm.className = "msg-time"; tm.value = m.time || Date.now(); tm.mode = "relative";
    meta.append(who, tm);
    const md = document.createElement("mk-markdown");
    md.mode = "im"; md.content = m.content || "";
    col.append(meta, md);
    row.append(av, col);
    return row;
  }));
}

async function selectSession(id) {
  state.activeID = id;
  const sess = state.sessions.find((s) => s.id === id);
  titleEl.textContent = sess?.name || id;
  renderSessions();
  if (live) {
    client.ui.setHeader({ title: sess?.name || id, subnav: true }).catch(() => {});
    const res = await client.api.get("/sessions/{sessionID}/messages", { path: { sessionID: id }, query: { limit: 50 } });
    state.messages = res?.data?.items || [];
  } else {
    state.messages = [{ id: "m-1", senderName: sess?.name || "Alice", content: "Hello from **morning-kit**!", time: new Date().toISOString() }];
  }
  renderMessages();
}

composer.addEventListener("mk-submit", async (e) => {
  composer.submitting = true;
  try {
    if (live) {
      const res = await client.api.post("/messages", {
        contextRevision: client.context?.contextRevision,
        body: { sessionID: state.activeID, contents: [{ type: "text", content: e.detail.text }] },
      });
      const sent = res?.data?.messages?.[0];
      if (sent) state.messages.push(sent);
    } else {
      state.messages.push({ id: "m-" + Date.now(), senderName: "You", content: e.detail.text, time: new Date().toISOString() });
    }
    renderMessages();
    e.detail.reset();
  } finally {
    composer.submitting = false;
  }
});

async function init() {
  if (live) {
    const res = await client.api.get("/sessions", { query: { limit: 50 } });
    state.sessions = res?.data?.items || [];
  } else {
    state.sessions = [{ id: "sess-1", name: "Alice" }, { id: "sess-2", name: "Team" }];
  }
  if (state.sessions[0]) await selectSession(state.sessions[0].id);
}

init();
</script>
</body>
</html>
`, name, name)
}

func injectUIIntoPythonScaffold(src, uiFileID string) string {
	uiBlock := `import os as _ui_os

UI_FILE_ID = ` + fmt.Sprintf("%q", uiFileID) + `
UI_MANIFEST_URI = "ui://manifest"
UI_MANIFEST_MIME = "application/vnd.morning.ui-manifest+json"
UI_PATH = _ui_os.path.join(_ui_os.path.dirname(_ui_os.path.abspath(__file__)), "ui", "index.html")


def read_ui_bytes():
    with open(UI_PATH, "rb") as fh:
        return fh.read()


def ui_manifest_text():
    raw = read_ui_bytes()
    return json.dumps({
        "builtinView": "conversation",
        "ui": {
            "document": f"media://{UI_FILE_ID}",
            "sha256": hashlib.sha256(raw).hexdigest(),
            "bridge": 1,
            "title": CHANNEL_NAME,
            "header": "view",
        },
    })


def handle_resources_list():
    raw = ui_manifest_text().encode("utf-8")
    return {
        "resources": [{
            "uri": UI_MANIFEST_URI,
            "name": "ui-manifest",
            "mimeType": UI_MANIFEST_MIME,
            "size": len(raw),
            "_meta": {"morning/sha256": hashlib.sha256(raw).hexdigest()},
        }],
    }


def handle_resources_read(params):
    if (params or {}).get("uri") != UI_MANIFEST_URI:
        return None
    return {
        "contents": [{
            "uri": UI_MANIFEST_URI,
            "mimeType": UI_MANIFEST_MIME,
            "text": ui_manifest_text(),
        }],
    }


def handle_file_read(params):
    file_id = (params or {}).get("fileID", "")
    if file_id != UI_FILE_ID:
        return None
    raw = read_ui_bytes()
    size = len(raw)
    if (params or {}).get("head"):
        return {"status": 200, "size": size, "contentType": "text/html; charset=utf-8", "eof": True}
    offset = max(0, int((params or {}).get("offset") or 0))
    length = int((params or {}).get("length") or size)
    if length <= 0:
        length = size
    chunk = raw[offset:offset + length]
    return {
        "status": 200,
        "size": size,
        "contentType": "text/html; charset=utf-8",
        "data": base64.b64encode(chunk).decode("ascii"),
        "eof": offset + len(chunk) >= size,
    }


`
	src = strings.Replace(src, "SESSIONS = [", uiBlock+"SESSIONS = [", 1)
	if strings.Contains(src, `elif method == "morning/file.read":`) {
		src = strings.Replace(
			src,
			`                    elif method == "tools/list":`+"\n"+`                        result = {"tools": declared_tools()}`,
			`                    elif method == "tools/list":`+"\n"+`                        result = {"tools": declared_tools()}`+"\n"+`                    elif method == "resources/list":`+"\n"+`                        result = handle_resources_list()`+"\n"+`                    elif method == "resources/read":`+"\n"+`                        result = handle_resources_read(params)`+"\n"+`                        if result is None:`+"\n"+`                            await send_ws({"jsonrpc": "2.0", "id": req_id, "error": {"code": -32002, "message": "Resource not found."}})`+"\n"+`                            continue`,
			1,
		)
		src = strings.Replace(
			src,
			`                    elif method == "morning/file.read":`+"\n"+`                        await send_ws({"jsonrpc": "2.0", "id": req_id, "error": {"code": 404, "message": "File not found."}})`+"\n"+`                        continue`,
			`                    elif method == "morning/file.read":`+"\n"+`                        result = handle_file_read(params)`+"\n"+`                        if result is None:`+"\n"+`                            await send_ws({"jsonrpc": "2.0", "id": req_id, "error": {"code": 404, "message": "File not found."}})`+"\n"+`                            continue`,
			1,
		)
	} else {
		src = strings.Replace(
			src,
			`            elif method == "tools/list":`+"\n"+`                res = {"tools": declared_tools()}`,
			`            elif method == "tools/list":`+"\n"+`                res = {"tools": declared_tools()}`+"\n"+`            elif method == "resources/list":`+"\n"+`                res = handle_resources_list()`+"\n"+`            elif method == "resources/read":`+"\n"+`                res = handle_resources_read(params)`+"\n"+`                if res is None:`+"\n"+`                    send({"jsonrpc": "2.0", "id": req_id, "error": {"code": -32002, "message": "Resource not found."}})`+"\n"+`                    continue`,
			1,
		)
		src = strings.Replace(
			src,
			`            elif method == "morning/channel.info":`+"\n"+`                res = {"displayName": CHANNEL_NAME, "selfID": "self-1"}`,
			`            elif method == "morning/channel.info":`+"\n"+`                res = {"displayName": CHANNEL_NAME, "selfID": "self-1"}`+"\n"+`            elif method == "morning/file.read":`+"\n"+`                res = handle_file_read(params)`+"\n"+`                if res is None:`+"\n"+`                    send({"jsonrpc": "2.0", "id": req_id, "error": {"code": 404, "message": "File not found."}})`+"\n"+`                    continue`,
			1,
		)
	}
	return src
}

func injectUIIntoTypeScriptScaffold(src, uiFileID string) string {
	uiBlock := `import { readFileSync } from "node:fs";

const UI_FILE_ID = ` + fmt.Sprintf("%q", uiFileID) + `;
const UI_MANIFEST_URI = "ui://manifest";
const UI_MANIFEST_MIME = "application/vnd.morning.ui-manifest+json";
const UI_FILE_URL = new URL("./ui/index.html", import.meta.url);

function readUIBytes(): Buffer {
  return readFileSync(UI_FILE_URL);
}

function uiManifestText(): string {
  const raw = readUIBytes();
  return JSON.stringify({
    builtinView: "conversation",
    ui: {
      document: "media://" + UI_FILE_ID,
      sha256: createHash("sha256").update(raw).digest("hex"),
      bridge: 1,
      title: CHANNEL_NAME,
      header: "view",
    },
  });
}

function handleResourcesList(): Record<string, unknown> {
  const raw = Buffer.from(uiManifestText(), "utf8");
  return {
    resources: [{
      uri: UI_MANIFEST_URI,
      name: "ui-manifest",
      mimeType: UI_MANIFEST_MIME,
      size: raw.length,
      _meta: { "morning/sha256": createHash("sha256").update(raw).digest("hex") },
    }],
  };
}

function handleResourcesRead(params: Record<string, unknown>): Record<string, unknown> | null {
  if (String(params?.uri ?? "") !== UI_MANIFEST_URI) return null;
  return {
    contents: [{
      uri: UI_MANIFEST_URI,
      mimeType: UI_MANIFEST_MIME,
      text: uiManifestText(),
    }],
  };
}

function handleFileRead(params: Record<string, unknown>): Record<string, unknown> | null {
  if (String(params?.fileID ?? "") !== UI_FILE_ID) return null;
  const raw = readUIBytes();
  const size = raw.length;
  if (params?.head) return { status: 200, size, contentType: "text/html; charset=utf-8", eof: true };
  const offset = Math.max(0, Number(params?.offset ?? 0));
  const reqLen = Number(params?.length ?? size);
  const len = reqLen > 0 ? reqLen : size;
  const chunk = raw.subarray(offset, offset + len);
  return { status: 200, size, contentType: "text/html; charset=utf-8", data: chunk.toString("base64"), eof: offset + chunk.length >= size };
}
`
	src = strings.Replace(src, `import { createHash } from "node:crypto";`, `import { createHash } from "node:crypto";`+"\n"+uiBlock, 1)
	if strings.Contains(src, `msg.method === "morning/file.read"`) {
		src = strings.Replace(
			src,
			`      } else if (msg.method === "tools/list") {`+"\n"+`        send({ jsonrpc: "2.0", id: msg.id, result: { tools: declaredTools() } });`,
			`      } else if (msg.method === "tools/list") {`+"\n"+`        send({ jsonrpc: "2.0", id: msg.id, result: { tools: declaredTools() } });`+"\n"+`      } else if (msg.method === "resources/list") {`+"\n"+`        send({ jsonrpc: "2.0", id: msg.id, result: handleResourcesList() });`+"\n"+`      } else if (msg.method === "resources/read") {`+"\n"+`        const resRead = handleResourcesRead(msg.params ?? {});`+"\n"+`        if (resRead === null) send({ jsonrpc: "2.0", id: msg.id, error: { code: -32002, message: "Resource not found." } });`+"\n"+`        else send({ jsonrpc: "2.0", id: msg.id, result: resRead });`,
			1,
		)
		src = strings.Replace(
			src,
			`      } else if (msg.method === "morning/file.read") {`+"\n"+`        send({ jsonrpc: "2.0", id: msg.id, error: { code: 404, message: "File not found." } });`,
			`      } else if (msg.method === "morning/file.read") {`+"\n"+`        const fileRes = handleFileRead(msg.params ?? {});`+"\n"+`        if (fileRes === null) send({ jsonrpc: "2.0", id: msg.id, error: { code: 404, message: "File not found." } });`+"\n"+`        else send({ jsonrpc: "2.0", id: msg.id, result: fileRes });`,
			1,
		)
	} else {
		src = strings.Replace(
			src,
			`    } else if (msg.method === "tools/list") {`+"\n"+`      send({ jsonrpc: "2.0", id: msg.id, result: { tools: declaredTools() } });`,
			`    } else if (msg.method === "tools/list") {`+"\n"+`      send({ jsonrpc: "2.0", id: msg.id, result: { tools: declaredTools() } });`+"\n"+`    } else if (msg.method === "resources/list") {`+"\n"+`      send({ jsonrpc: "2.0", id: msg.id, result: handleResourcesList() });`+"\n"+`    } else if (msg.method === "resources/read") {`+"\n"+`      const resRead = handleResourcesRead(msg.params ?? {});`+"\n"+`      if (resRead === null) send({ jsonrpc: "2.0", id: msg.id, error: { code: -32002, message: "Resource not found." } });`+"\n"+`      else send({ jsonrpc: "2.0", id: msg.id, result: resRead });`,
			1,
		)
		src = strings.Replace(
			src,
			`    } else if (msg.method === "morning/channel.info") {`+"\n"+`      send({ jsonrpc: "2.0", id: msg.id, result: { displayName: CHANNEL_NAME, selfID: "self-1" } });`,
			`    } else if (msg.method === "morning/channel.info") {`+"\n"+`      send({ jsonrpc: "2.0", id: msg.id, result: { displayName: CHANNEL_NAME, selfID: "self-1" } });`+"\n"+`    } else if (msg.method === "morning/file.read") {`+"\n"+`      const fileRes = handleFileRead(msg.params ?? {});`+"\n"+`      if (fileRes === null) send({ jsonrpc: "2.0", id: msg.id, error: { code: 404, message: "File not found." } });`+"\n"+`      else send({ jsonrpc: "2.0", id: msg.id, result: fileRes });`,
			1,
		)
	}
	return src
}

func injectUIIntoGoYamuxScaffold(src, uiFileID string) string {
	src = strings.Replace(
		src,
		`	"context"`+"\n",
		`	"context"`+"\n"+`	"crypto/sha256"`+"\n"+`	_ "embed"`+"\n"+`	"encoding/hex"`+"\n",
		1,
	)
	src = strings.Replace(
		src,
		`	"os"`+"\n",
		`	"net/http"`+"\n"+`	"os"`+"\n"+`	"strings"`+"\n",
		1,
	)
	src = strings.Replace(
		src,
		`const (`,
		`//go:embed ui/index.html`+"\n"+`var uiHTML []byte`+"\n\n"+`const uiFileID = `+fmt.Sprintf("%q", uiFileID)+"\n\n"+`const (`,
		1,
	)
	uiWire := `	uiSum := sha256.Sum256(uiHTML)
	uiSHA := hex.EncodeToString(uiSum[:])
	must(svc.Files(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fileID, _, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/files/"), "/")
		if fileID != uiFileID {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(uiHTML)
	})))
	must(svc.UI(model.UIManifest{
		BuiltinView: "conversation",
		UI:          &model.CustomUI{Document: "media://" + uiFileID, SHA256: uiSHA, Bridge: 1, Title: channelName, Header: model.CustomUIHeaderView},
	}))
`
	return strings.Replace(src, `	must(svc.Handle(model.ToolChannelInfo,`, uiWire+`	must(svc.Handle(model.ToolChannelInfo,`, 1)
}

func injectUIIntoGoJSONRPCScaffold(src, uiFileID string) string {
	src = strings.Replace(
		src,
		`	"crypto/sha256"`+"\n",
		`	"crypto/sha256"`+"\n"+`	_ "embed"`+"\n",
		1,
	)
	src = strings.Replace(
		src,
		`const (`,
		`//go:embed ui/index.html`+"\n"+`var uiHTML []byte`+"\n\n"+`const (
	uiFileID       = `+fmt.Sprintf("%q", uiFileID)+`
	uiManifestURI  = "ui://manifest"
	uiManifestMIME = "application/vnd.morning.ui-manifest+json"
)

func uiManifestJSON() []byte {
	sum := sha256.Sum256(uiHTML)
	raw, _ := json.Marshal(map[string]any{
		"builtinView": "conversation",
		"ui": map[string]any{
			"document": "media://" + uiFileID,
			"sha256":   hex.EncodeToString(sum[:]),
			"bridge":   1,
			"title":    channelName,
			"header":   "view",
		},
	})
	return raw
}

const (`,
		1,
	)
	resourceCases := `	case "tools/list":
		return map[string]any{"tools": declaredTools()}, nil, false
	case "resources/list":
		raw := uiManifestJSON()
		sum := sha256.Sum256(raw)
		return map[string]any{
			"resources": []map[string]any{{
				"uri":      uiManifestURI,
				"name":     "ui-manifest",
				"mimeType": uiManifestMIME,
				"size":     len(raw),
				"_meta":    map[string]any{"morning/sha256": hex.EncodeToString(sum[:])},
			}},
		}, nil, false
	case "resources/read":
		var req struct {
			URI string ` + "`json:\"uri\"`" + `
		}
		if err := json.Unmarshal(rawParams, &req); err != nil || req.URI == "" {
			return nil, &rpcError{Code: 400, Message: "Invalid params."}, false
		}
		if req.URI != uiManifestURI {
			return nil, &rpcError{Code: -32002, Message: "Resource not found."}, false
		}
		return map[string]any{
			"contents": []map[string]any{{
				"uri":      uiManifestURI,
				"mimeType": uiManifestMIME,
				"text":     string(uiManifestJSON()),
			}},
		}, nil, false`
	src = strings.Replace(
		src,
		`	case "tools/list":`+"\n"+`		return map[string]any{"tools": declaredTools()}, nil, false`,
		resourceCases,
		1,
	)
	fileReadCase := `	case "morning/file.read":
		var req struct {
			FileID string ` + "`json:\"fileID\"`" + `
			Offset int64  ` + "`json:\"offset\"`" + `
			Length int    ` + "`json:\"length\"`" + `
			Head   bool   ` + "`json:\"head\"`" + `
		}
		if err := json.Unmarshal(rawParams, &req); err != nil || req.FileID != uiFileID {
			return nil, &rpcError{Code: 404, Message: "File not found."}, false
		}
		size := int64(len(uiHTML))
		if req.Head {
			return map[string]any{"status": 200, "size": size, "contentType": "text/html; charset=utf-8", "eof": true}, nil, false
		}
		start := int(max(0, min(req.Offset, size)))
		length := req.Length
		if length <= 0 {
			length = len(uiHTML)
		}
		end := min(len(uiHTML), start+length)
		return map[string]any{
			"status":      200,
			"size":        size,
			"contentType": "text/html; charset=utf-8",
			"data":        base64.StdEncoding.EncodeToString(uiHTML[start:end]),
			"eof":         end >= len(uiHTML),
		}, nil, false`
	src = strings.Replace(
		src,
		`	case "morning/file.read":`+"\n"+`		return nil, &rpcError{Code: 404, Message: "File not found."}, false`,
		fileReadCase,
		1,
	)
	return src
}
