import { expect, type APIRequestContext, type Page } from "@playwright/test";
import { createServer, type IncomingHttpHeaders, type Server, type ServerResponse } from "node:http";

export const ADMIN_KEY = process.env.E2E_ADMIN_KEY!;

type ApiOptions = {
  method?: string;
  data?: unknown;
  params?: Record<string, string | number | boolean>;
  token?: string;
  headers?: Record<string, string>;
};

export type FakeModelRequest = {
  method: string;
  path: string;
  body: Record<string, unknown>;
};

export type FakeModelServer = {
  baseURL: string;
  readonly requests: FakeModelRequest[];
  close: () => Promise<void>;
};

export type WebhookDelivery = {
  method: string;
  path: string;
  headers: IncomingHttpHeaders;
  rawBody: string;
  json?: unknown;
};

export type WebhookReceiver = {
  url: string;
  readonly deliveries: WebhookDelivery[];
  close: () => Promise<void>;
};

export type InlinePluginOptions = {
  manifest: Record<string, unknown>;
  files?: Record<string, string | Buffer>;
  token?: string;
};

function readRequestBody(stream: NodeJS.ReadableStream): Promise<string> {
  return new Promise((resolve, reject) => {
    const chunks: Buffer[] = [];
    stream.on("data", (chunk: Buffer | string) => {
      chunks.push(typeof chunk === "string" ? Buffer.from(chunk, "utf8") : chunk);
    });
    stream.on("end", () => resolve(Buffer.concat(chunks).toString("utf8")));
    stream.on("error", reject);
  });
}

function closeHTTPServer(server: Server): Promise<void> {
  server.closeAllConnections();
  return new Promise(resolve => {
    server.close(() => resolve());
  });
}

function listenHTTPServer(server: Server): Promise<number> {
  return new Promise((resolve, reject) => {
    const onError = (error: Error) => {
      server.off("listening", onListening);
      reject(error);
    };
    const onListening = () => {
      server.off("error", onError);
      const address = server.address();
      if (!address || typeof address === "string") {
        reject(new Error("Loopback HTTP server did not bind a TCP port"));
        return;
      }
      resolve(address.port);
    };
    server.once("error", onError);
    server.once("listening", onListening);
    server.listen(0, "127.0.0.1");
  });
}

function replyHandlerError(res: ServerResponse, error: unknown): void {
  const message = error instanceof Error ? error.message : String(error);
  if (!res.headersSent) {
    res.writeHead(500, { "Content-Type": "application/json" }).end(JSON.stringify({ error: message }));
    return;
  }
  if (!res.writableEnded) {
    res.end();
  }
}

/** Logs the Playwright page into the disposable Morning instance with an API key. */
export async function loginAsAdmin(page: Page, token = ADMIN_KEY): Promise<void> {
  const response = await page.request.post("/api/v1/login", { data: { key: token } });
  expect(response.ok(), `POST /api/v1/login: ${response.status()} ${await response.text()}`).toBe(true);
}

/** Calls a Morning JSON API endpoint with bearer authentication and unwraps its ok envelope. */
export async function apiJSON<T = unknown>(
  request: APIRequestContext,
  path: string,
  options: ApiOptions = {},
): Promise<T> {
  const endpoint = path.startsWith("/api/") ? path : `/api/v1/${path.replace(/^\/+/, "")}`;
  const method = options.method ?? (options.data === undefined ? "GET" : "POST");
  const token = options.token ?? ADMIN_KEY;
  const response = await request.fetch(endpoint, {
    method,
    headers: {
      Authorization: `Bearer ${token}`,
      ...options.headers,
    },
    params: options.params,
    ...(options.data === undefined ? {} : { data: options.data }),
  });
  const text = await response.text();
  let parsed: { code?: string; data?: T } | undefined;
  try {
    parsed = JSON.parse(text) as { code?: string; data?: T };
  } catch {
    parsed = undefined;
  }
  expect(response.ok(), `${method} ${endpoint}: ${response.status()} ${text}`).toBe(true);
  expect(parsed?.code, `${method} ${endpoint}: ${text}`).toBe("ok");
  return parsed!.data as T;
}

/** Starts a deterministic loopback OpenAI Responses SSE server on 127.0.0.1:0. */
export async function startFakeModelServer(options: {
  models?: string[];
  reply?: (body: Record<string, unknown>, index: number) => string;
} = {}): Promise<FakeModelServer> {
  const modelIDs = options.models ?? ["loopback-model"];
  const requests: FakeModelRequest[] = [];
  let seq = 0;

  const server = createServer((req, res) => {
    const url = new URL(req.url ?? "/", "http://127.0.0.1");
    if (req.method === "GET" && (url.pathname === "/models" || url.pathname === "/v1/models")) {
      res.writeHead(200, { "Content-Type": "application/json" }).end(
        JSON.stringify({ data: modelIDs.map(id => ({ id })) }),
      );
      return;
    }
    if (req.method === "POST" && (url.pathname === "/responses" || url.pathname === "/v1/responses")) {
      void readRequestBody(req)
        .then(raw => {
          const body = raw ? (JSON.parse(raw) as Record<string, unknown>) : {};
          const index = seq;
          seq += 1;
          requests.push({ method: req.method ?? "POST", path: url.pathname, body });
          const text = options.reply ? options.reply(body, index) : `Loopback reply #${index + 1}`;
          const responseID = `resp_loopback_${index + 1}`;
          const responsePayload = {
            id: responseID,
            status: "completed",
            output: [
              {
                type: "message",
                role: "assistant",
                content: [{ type: "output_text", text }],
              },
            ],
            usage: { input_tokens: 8, output_tokens: 8 },
          };
          if (body.stream === false) {
            res.writeHead(200, { "Content-Type": "application/json" }).end(JSON.stringify(responsePayload));
            return;
          }
          const frames = [
            `data: ${JSON.stringify({ type: "response.output_text.delta", delta: text })}\n\n`,
            `data: ${JSON.stringify({ type: "response.completed", response: responsePayload })}\n\n`,
          ].join("");
          res.writeHead(200, { "Content-Type": "text/event-stream", "Cache-Control": "no-cache" }).end(frames);
        })
        .catch(error => replyHandlerError(res, error));
      return;
    }
    res.writeHead(404, { "Content-Type": "application/json" }).end(JSON.stringify({ error: "not_found" }));
  });

  const port = await listenHTTPServer(server);
  return {
    baseURL: `http://127.0.0.1:${port}`,
    requests,
    close: () => closeHTTPServer(server),
  };
}

/** Starts a loopback HTTP webhook receiver on 127.0.0.1:0 that records every delivery. */
export async function startWebhookReceiver(): Promise<WebhookReceiver> {
  const deliveries: WebhookDelivery[] = [];
  const server = createServer((req, res) => {
    void readRequestBody(req)
      .then(rawBody => {
        let json: unknown;
        try {
          json = rawBody ? JSON.parse(rawBody) : undefined;
        } catch {
          json = undefined;
        }
        deliveries.push({
          method: req.method ?? "POST",
          path: req.url ?? "/",
          headers: req.headers,
          rawBody,
          json,
        });
        res.writeHead(200, { "Content-Type": "application/json" }).end(JSON.stringify({ ok: true }));
      })
      .catch(error => replyHandlerError(res, error));
  });

  const port = await listenHTTPServer(server);
  return {
    url: `http://127.0.0.1:${port}/hook`,
    deliveries,
    close: () => closeHTTPServer(server),
  };
}

/** Installs an inline synthetic plugin bundle via POST /api/v1/call (plugin.install). */
export async function installInlinePlugin(
  request: APIRequestContext,
  options: InlinePluginOptions,
): Promise<unknown> {
  const encodedFiles: Record<string, string> = {};
  for (const [name, content] of Object.entries(options.files ?? {})) {
    encodedFiles[name] = Buffer.isBuffer(content)
      ? content.toString("base64")
      : Buffer.from(content, "utf8").toString("base64");
  }
  return apiJSON(request, "call", {
    method: "POST",
    token: options.token,
    data: {
      name: "plugin.install",
      args: {
        op: "install",
        bundle: {
          manifest: options.manifest,
          files: encodedFiles,
        },
      },
    },
  });
}
