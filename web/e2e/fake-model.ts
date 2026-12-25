import http from "node:http";

/** A Responses SSE source: the test releases completion after seeing the first delta. */
export function startFakeModel(port: number): Promise<http.Server> {
  const pending = new Map<string, () => void>();
  const server = http.createServer((req, res) => {
    const url = new URL(req.url!, "http://localhost");
    if (req.method === "GET" && url.pathname === "/models") {
      res.writeHead(200, { "Content-Type": "application/json" });
      res.end(JSON.stringify({ data: [{ id: "e2e-model" }] }));
      return;
    }
    if (req.method === "POST" && url.pathname === "/finish") {
      const finish = pending.get(url.searchParams.get("prompt") ?? "");
      if (!finish) { res.writeHead(404).end("No pending response"); return; }
      finish();
      res.writeHead(200).end();
      return;
    }
    if (req.method !== "POST" || url.pathname !== "/responses") {
      res.writeHead(404).end();
      return;
    }
    let raw = "";
    req.setEncoding("utf8");
    req.on("data", (chunk) => (raw += chunk));
    req.on("end", () => {
      let body: { stream?: boolean; input?: { role?: string; content?: unknown }[] };
      try { body = JSON.parse(raw); } catch { res.writeHead(400).end("Invalid JSON"); return; }
      const rawPrompt = body.input?.findLast((item) => item.role === "user")?.content;
      const prompt = typeof rawPrompt === "string" ? rawPrompt.split("\n\n")[0] : undefined;
      if (!body.stream || typeof prompt !== "string" || !prompt) { res.writeHead(400).end("Expected streamed text input"); return; }
      const prefix = "E2E 助手回复：";
      res.writeHead(200, { "Content-Type": "text/event-stream" });
      const send = (frame: unknown) => res.write(`data: ${JSON.stringify(frame)}\n\n`);
      pending.set(prompt, () => {
        send({ type: "response.output_text.delta", delta: prompt });
        send({ type: "response.completed", response: {
          id: "e2e-response", status: "completed",
          output: [{ type: "message", role: "assistant", content: [{ type: "output_text", text: prefix + prompt }] }],
          usage: { input_tokens: 10, output_tokens: 5 },
        } });
        res.end();
        pending.delete(prompt);
      });
      res.on("close", () => pending.delete(prompt));
      send({ type: "response.output_text.delta", delta: prefix });
    });
  });
  return new Promise((resolve) => server.listen(port, "0.0.0.0", () => resolve(server)));
}
