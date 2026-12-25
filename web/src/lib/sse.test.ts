import { afterEach, describe, expect, it, vi } from "vitest";
import { errorsChinese, errorsEnglish } from "@/locales/errors";
import { chooseLocale } from "@/locales/locale-state";
import { ApiError, errorMessage, type ChatStreamEvent } from "./api";
import { readChatStream, SSEParser } from "./sse";

const encoder = new TextEncoder();
afterEach(() => {
  chooseLocale("");
  vi.restoreAllMocks();
});

/** streamBody feeds raw SSE chunks and records whether the consumer released the connection. */
function streamBody(chunks: string[], probe: { cancelled: boolean }, { close = true }: { close?: boolean } = {}): ReadableStream<Uint8Array> {
  return new ReadableStream<Uint8Array>({
    start(controller) {
      for (const chunk of chunks) controller.enqueue(encoder.encode(chunk));
      if (close) controller.close();
    },
    cancel() {
      probe.cancelled = true;
    },
  });
}

/** sseResponse is the success path of the messages endpoint: 200 with an event-stream body. */
function sseResponse(body: BodyInit, { status = 200, statusText, headers = {} }: { status?: number; statusText?: string; headers?: Record<string, string> } = {}): Response {
  return new Response(body, { status, statusText, headers: { "Content-Type": "text/event-stream", ...headers } });
}

/** readError resolves with the rejection reason so assertions stay about the failure itself. */
async function readError(promise: Promise<unknown>): Promise<unknown> {
  return promise.catch((error: unknown) => error);
}

describe("SSEParser", () => {
  it("decodes frames split across chunks", () => {
    const p = new SSEParser();
    expect(p.push('data: {"type":"submessage","messageID":"t1"}\n')).toEqual([]);
    expect(p.push('\ndata: {"type":"submessage.delta","delta":"hi"}\n\n')).toEqual([
      { type: "submessage", messageID: "t1" },
      { type: "submessage.delta", delta: "hi" },
    ]);
  });

  it("normalises CRLF and joins multi-line data", () => {
    const p = new SSEParser();
    expect(p.push('data: {"type":\r\ndata: "done"}\r\n\r\n')).toEqual([{ type: "done" }]);
  });

  it("skips comments and malformed frames without losing later frames", () => {
    const p = new SSEParser();
    expect(p.push(': keepalive\n\ndata: {broken\n\ndata: {"type":"error","text":"failed"}\n\n')).toEqual([{ type: "error", text: "failed" }]);
  });

  it("keeps an incomplete trailing frame buffered", () => {
    const p = new SSEParser();
    expect(p.push('data: {"type":"done"}')).toEqual([]);
    expect(p.push("\n\n")).toEqual([{ type: "done" }]);
  });

  it("holds a trailing CR without emitting or dropping frames", () => {
    const p = new SSEParser();
    expect(p.push('data: {"type":"done"}\n\n\r')).toEqual([{ type: "done" }]);
    expect(p.push('data: {"type":"error","text":"failed"}\r')).toEqual([]);
    expect(p.push("\n\r\n")).toEqual([{ type: "error", text: "failed" }]);
    const cr = new SSEParser();
    expect(cr.push('data: {"type":"sent"}\r')).toEqual([]);
    expect(cr.push("\r")).toEqual([]);
    expect(cr.push("\n")).toEqual([{ type: "sent" }]);
  });

  it("finishes a frame whose blank line ended on a held CR", () => {
    const p = new SSEParser();
    expect(p.push('data: {"type":"done"}\r\r')).toEqual([]);
    expect(p.finish()).toEqual([{ type: "done" }]);
    const lf = new SSEParser();
    expect(lf.push('data: {"type":"done"}\n\n')).toEqual([{ type: "done" }]);
    expect(p.finish()).toEqual([]);
  });

  it("treats lone CR line endings in a multi-line data frame like LF", () => {
    const expected = [{ type: "done" }];
    const cr = new SSEParser();
    expect([...cr.push('data: {"type":\rdata: "done"}\r\r'), ...cr.finish()]).toEqual(expected);
    const closedByLF = new SSEParser();
    expect(closedByLF.push('data: {"type":\rdata: "done"}\n\n')).toEqual(expected);
    const lf = new SSEParser();
    expect([...lf.push('data: {"type":\ndata: "done"}\n\n'), ...lf.finish()]).toEqual(expected);
  });

  it("does not dispatch a frame that ends without a blank line", () => {
    const partial = new SSEParser();
    expect(partial.push('data: {"type":"done"}')).toEqual([]);
    expect(partial.finish()).toEqual([]);
    const complete = new SSEParser();
    expect([...complete.push('data: {"type":"done"}\n\n'), ...complete.finish()]).toEqual([{ type: "done" }]);
  });

  it("decodes a frame identically wherever the chunk boundary falls", () => {
    const samples: Array<{ frame: string; events: ChatStreamEvent[] }> = [
      {
        frame: 'data: {"type":"submessage.delta","delta":"hi"}\n\ndata: {"type":"done"}\n\n',
        events: [{ type: "submessage.delta", delta: "hi" }, { type: "done" }],
      },
      {
        frame: 'data: {"type":\r\ndata: "done"}\r\n\r\n',
        events: [{ type: "done" }],
      },
    ];
    for (const { frame, events } of samples) {
      for (let split = 0; split <= frame.length; split++) {
        const p = new SSEParser();
        const got = [...p.push(frame.slice(0, split)), ...p.push(frame.slice(split))];
        expect({ split, got }).toEqual({ split, got: events });
      }
      const crlf = frame.indexOf("\r\n");
      if (crlf >= 0) {
        const p = new SSEParser();
        expect([...p.push(frame.slice(0, crlf + 1)), ...p.push(frame.slice(crlf + 1))]).toEqual(events);
      }
    }
  });
});

describe("readChatStream", () => {
  it("treats done as a completed stream", async () => {
    const body = 'data: {"type":"sent","messages":[{"id":"m1","sessionID":"s1"}]}\n\ndata: {"type":"done"}\n\n';
    const response = sseResponse(body);
    const types: string[] = [];
    const outcome = await readChatStream(response, (event) => types.push(event.type ?? ""));
    expect(outcome).toEqual({ finished: true });
    expect(types).toEqual(["sent", "done"]);
  });

  it("reports unfinished when the stream ends without done or error", async () => {
    const events: ChatStreamEvent[] = [];
    const response = sseResponse(
      streamBody(['data: {"type":"sent","messages":[{"id":"m1","sessionID":"s1"}]}\n\ndata: {"type":"message","message":{"id":"m2"}}\n\n'], { cancelled: false }),
    );
    const outcome = await readChatStream(response, (event) => events.push(event));
    expect(outcome).toEqual({ finished: false });
    expect(events).toEqual([{ type: "sent", messages: [{ id: "m1", sessionID: "s1" }] }, { type: "message", message: { id: "m2" } }]);
  });

  it("delivers frames terminated by CR CR at the end of the stream", async () => {
    const events: ChatStreamEvent[] = [];
    const response = sseResponse(
      streamBody(['data: {"type":"submessage","messageID":"t1"}\r\rdata: {"type":"done"}\r\r'], { cancelled: false }),
    );
    const outcome = await readChatStream(response, (event) => events.push(event));
    expect(outcome).toEqual({ finished: true });
    expect(events).toEqual([{ type: "submessage", messageID: "t1" }, { type: "done" }]);
  });

  it("keeps the CR CR stream outcome the same wherever the chunks split", async () => {
    const frame = 'data: {"type":"sent","messages":[]}\r\rdata: {"type":"done"}\r\r';
    const expectedEvents: ChatStreamEvent[] = [{ type: "sent", messages: [] }, { type: "done" }];
    for (let split = 0; split <= frame.length; split++) {
      const events: ChatStreamEvent[] = [];
      const response = sseResponse(streamBody([frame.slice(0, split), frame.slice(split)], { cancelled: false }));
      const outcome = await readChatStream(response, (event) => events.push(event));
      expect({ split, outcome, events }).toEqual({ split, outcome: { finished: true }, events: expectedEvents });
    }
  });

  it("treats an error frame as a completed stream and forwards it", async () => {
    const events: ChatStreamEvent[] = [];
    const response = sseResponse('data: {"type":"submessage","messageID":"t1"}\n\ndata: {"type":"error","text":"运行已中断"}\n\n');
    const outcome = await readChatStream(response, (event) => events.push(event));
    expect(outcome).toEqual({ finished: true });
    expect(events).toEqual([{ type: "submessage", messageID: "t1" }, { type: "error", text: "运行已中断" }]);
  });

  it("raises ApiError with the response status, code, message and reqid", async () => {
    const events: string[] = [];
    const response = new Response(JSON.stringify({ code: "common.conflict", message: "会话正在运行" }), {
      status: 409,
      statusText: "Conflict",
      headers: { "Content-Type": "application/json", "X-Reqid": "req-42" },
    });
    const error = await readError(readChatStream(response, (event) => events.push(event.type ?? "")));
    expect(error).toBeInstanceOf(ApiError);
    expect(error).toMatchObject({ status: 409, code: "common.conflict", message: "会话正在运行", requestID: "req-42" });
    expect(events).toEqual([]);
  });

  it("preserves semantic code, messageParams and data for localized errorMessage", async () => {
    const events: string[] = [];
    const offlineResp = new Response(
      JSON.stringify({
        code: "channel.offline",
        message: "Channel offline.",
        messageParams: { channel: "demo" },
        data: { channelID: "ch_1" },
      }),
      {
        status: 503,
        statusText: "Service Unavailable",
        headers: { "Content-Type": "application/json", "X-Reqid": "req-44" },
      },
    );
    const offlineError = await readError(readChatStream(offlineResp, (event) => events.push(event.type ?? "")));
    expect(offlineError).toBeInstanceOf(ApiError);
    expect(offlineError).toMatchObject({
      status: 503,
      code: "channel.offline",
      message: "Channel offline.",
      messageParams: { channel: "demo" },
      data: { channelID: "ch_1" },
      requestID: "req-44",
    });
    chooseLocale("en");
    expect(errorMessage(offlineError)).toBe(errorsEnglish["channel.offline"]);
    chooseLocale("zh-Hans");
    expect(errorMessage(offlineError)).toBe(errorsChinese["channel.offline"]);

    const tooLargeResp = new Response(
      JSON.stringify({
        code: "file.too_large",
        message: "File exceeds 4096 bytes.",
        messageParams: { maxBytes: 4096 },
        data: { limit: 4096 },
      }),
      {
        status: 413,
        statusText: "Payload Too Large",
        headers: { "Content-Type": "application/json", "X-Reqid": "req-45" },
      },
    );
    const tooLargeError = await readError(readChatStream(tooLargeResp, (event) => events.push(event.type ?? "")));
    expect(tooLargeError).toBeInstanceOf(ApiError);
    expect(tooLargeError).toMatchObject({
      status: 413,
      code: "file.too_large",
      message: "File exceeds 4096 bytes.",
      messageParams: { maxBytes: 4096 },
      data: { limit: 4096 },
      requestID: "req-45",
    });
    chooseLocale("en");
    expect(errorMessage(tooLargeError)).toBe("File exceeds the 4.0 KB limit.");
    chooseLocale("zh-Hans");
    expect(errorMessage(tooLargeError)).toBe("文件大小超过 4.0 KB 上限。");
    expect(events).toEqual([]);
  });

  it("falls back to the status text for a non-JSON error body", async () => {
    const response = new Response("upstream unavailable", { status: 502, statusText: "Bad Gateway", headers: { "Content-Type": "text/plain", "X-Reqid": "req-43" } });
    const error = await readError(readChatStream(response, () => {}));
    expect(error).toBeInstanceOf(ApiError);
    expect(error).toMatchObject({ status: 502, code: "", message: "Bad Gateway", requestID: "req-43", data: undefined, messageParams: undefined });
  });

  it("rejects a 2xx response that is not an event stream", async () => {
    const events: string[] = [];
    const response = new Response('{"type":"done"}', { status: 200, statusText: "OK", headers: { "Content-Type": "application/json" } });
    const error = await readError(readChatStream(response, (event) => events.push(event.type ?? "")));
    expect(error).toBeInstanceOf(ApiError);
    expect(error).toMatchObject({ status: 200, message: "OK" });
    expect(events).toEqual([]);
  });

  it("propagates a handler error and releases the connection", async () => {
    const probe = { cancelled: false };
    const handlerError = new Error("handler failed");
    const types: string[] = [];
    const response = sseResponse(streamBody(['data: {"type":"sent","messages":[]}\n\n'], probe, { close: false }));
    const error = await readError(
      readChatStream(response, (event) => {
        types.push(event.type ?? "");
        throw handlerError;
      }),
    );
    expect(error).toBe(handlerError);
    expect(types).toEqual(["sent"]);
    await vi.waitFor(() => expect(probe.cancelled).toBe(true));
  });

  it("rejects an aborted stream and cancels the reader", async () => {
    const probe = { cancelled: false };
    const cancel = vi.spyOn(ReadableStreamDefaultReader.prototype, "cancel");
    const controller = new AbortController();
    const response = sseResponse(
      new ReadableStream<Uint8Array>({
        start(stream) {
          stream.enqueue(encoder.encode('data: {"type":"submessage","messageID":"t1"}\n\n'));
          controller.signal.addEventListener("abort", () => stream.error(new DOMException("The operation was aborted.", "AbortError")));
        },
        cancel() {
          probe.cancelled = true;
        },
      }),
    );
    const events: string[] = [];
    const pending = readError(readChatStream(response, (event) => events.push(event.type ?? "")));
    await vi.waitFor(() => expect(events).toEqual(["submessage"]));
    expect(cancel).not.toHaveBeenCalled();
    controller.abort();
    const error = await pending;
    expect((error as Error).name).toBe("AbortError");
    expect(events).toEqual(["submessage"]);
    expect(cancel).toHaveBeenCalled();
  });
});
