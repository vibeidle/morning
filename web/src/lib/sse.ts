import { useEffect, useEffectEvent, useLayoutEffect, useRef } from "react";
import { client, errorFrom, unwrap, type ChatStreamEvent, type Schemas } from "./api";

/**
 * SSEParser incrementally decodes `data: {JSON}` frames separated by a blank line.
 * Multi-line data fields are joined even when CRLF spans chunks. Comments and other fields are
 * ignored. A malformed JSON frame is skipped so a later completion event can still arrive.
 */
export class SSEParser {
  private buffer = "";

  push(chunk: string): ChatStreamEvent[] {
    const pending = this.buffer + chunk;
    const held = pending.endsWith("\r") ? "\r" : "";
    this.buffer = (held ? pending.slice(0, -1) : pending).replace(/\r\n?/g, "\n") + held;
    return this.drain();
  }

  /**
   * finish decodes the frames completed by the end of the stream. A lone CR already ends a line in
   * SSE, so a CR still held for a possible split CRLF is a line break once no more bytes follow;
   * leaving it would keep the final frame's blank line from ever arriving.
   */
  finish(): ChatStreamEvent[] {
    if (this.buffer.endsWith("\r")) this.buffer = `${this.buffer.slice(0, -1)}\n`;
    return this.drain();
  }

  /** drain removes and parses every frame already terminated by a blank line in the buffer. */
  private drain(): ChatStreamEvent[] {
    const events: ChatStreamEvent[] = [];
    let index: number;
    while ((index = this.buffer.indexOf("\n\n")) >= 0) {
      const frame = this.buffer.slice(0, index);
      this.buffer = this.buffer.slice(index + 2);
      const data = frame
        .split("\n")
        .filter((line) => line.startsWith("data:"))
        .map((line) => line.slice(5).replace(/^ /, ""))
        .join("\n");
      if (!data) continue;
      try {
        events.push(JSON.parse(data) as ChatStreamEvent);
      } catch {
      }
    }
    return events;
  }
}

export type StreamOutcome = { finished: boolean };

/** readChatStream uses the HTTP status text for non-JSON errors and releases the reader even on abort or handler failure. */
export async function readChatStream(response: Response, onEvent: (event: ChatStreamEvent) => void): Promise<StreamOutcome> {
  if (!response.ok || !response.body || !response.headers.get("Content-Type")?.includes("text/event-stream")) {
    let body: unknown;
    try {
      body = await response.json();
    } catch {
    }
    throw errorFrom(response, body);
  }
  const reader = response.body.pipeThrough(new TextDecoderStream()).getReader();
  const parser = new SSEParser();
  let outcome: StreamOutcome = { finished: false };
  const emit = (events: ChatStreamEvent[]) => {
    for (const event of events) {
      onEvent(event);
      if (event.type === "done" || event.type === "error") outcome = { finished: true };
    }
  };
  try {
    for (;;) {
      const { value, done } = await reader.read();
      if (done) {
        emit(parser.finish());
        break;
      }
      emit(parser.push(value));
    }
  } finally {
    reader.cancel().catch(() => {});
  }
  return outcome;
}

export function useChatStream(sessionID: string | undefined, onSwitch: () => void, scopeKey?: string) {
  const active = useRef<AbortController>(undefined);
  const adopted = useRef<string>(undefined);
  const reset = useEffectEvent(onSwitch);
  const effectiveScope = sessionID ?? scopeKey ?? "";
  useLayoutEffect(() => {
    if (sessionID && adopted.current === sessionID) return;
    active.current?.abort();
    adopted.current = undefined;
    reset();
  }, [sessionID, effectiveScope]);
  useEffect(() => () => active.current?.abort(), []);

  return function start(
    contents: Schemas["http.ChatSendReq"]["contents"],
    onEvent: (event: ChatStreamEvent) => void,
    options?: { sessionID?: string; permissionMode?: Schemas["http.ChatSendReq"]["permissionMode"] },
  ) {
    const controller = new AbortController();
    active.current?.abort();
    active.current = controller;
    const { signal } = controller;
    const overrideSessionID = options?.sessionID;
    const permissionMode = options?.permissionMode;
    const targetSessionID = overrideSessionID ?? sessionID ?? "";
    if (!sessionID && overrideSessionID) {
      adopted.current = overrideSessionID;
    }
    const body: Schemas["http.ChatSendReq"] = {
      sessionID: targetSessionID,
      contents,
      stream: true,
      ...(permissionMode ? { permissionMode } : {}),
    };
    const result = client.POST("/api/v1/chat/messages", { body, parseAs: "stream", signal })
      .then(async result => {
        if (!result.response.ok) await unwrap(Promise.resolve(result));
        return readChatStream(result.response, event => {
          if (signal.aborted) return;
          if (!sessionID && event.type === "sent") adopted.current ??= event.messages?.[0]?.sessionID ?? event.data?.sessionID;
          onEvent(event);
        });
      }).finally(() => { if (active.current === controller) active.current = undefined; });
    return { signal, result };
  };
}
