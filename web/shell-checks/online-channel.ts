import { randomBytes } from "node:crypto";
import net from "node:net";

export type OnlineMessage = {
  id: string;
  sessionID: string;
  senderID: string;
  senderName: string;
  type: string;
  content: string;
  time: string;
};

export type OnlineSession = {
  id: string;
  name: string;
  contactID?: string;
  groupID?: string;
  lastMessageTime?: string;
  content?: string;
};

export type OnlineContact = {
  id: string;
  name: string;
  displayName?: string;
  sortName?: string;
  remark?: string;
  avatarURL?: string;
  phones?: string[];
  emails?: string[];
  company?: string;
  department?: string;
  job?: string;
  signature?: string;
  country?: string;
  province?: string;
  city?: string;
  isContact?: boolean;
  labels?: string[];
};

export type OnlineGroupMember = {
  contactID: string;
  name?: string;
  displayName?: string;
  sortName?: string;
  remark?: string;
  nickName?: string;
};

export type OnlineGroup = {
  id: string;
  name: string;
  displayName?: string;
  sortName?: string;
  remark?: string;
  avatarURL?: string;
  announcement?: string;
  ownerID?: string;
  members?: OnlineGroupMember[];
};

export type SentMessageRecord = {
  sessionID: string;
  contents: Array<{ type: string; content: string }>;
  messages: OnlineMessage[];
};

export type OnlineChannelOptions = {
  selfID?: string;
  selfName?: string;
  contacts?: OnlineContact[];
  groups?: OnlineGroup[];
  sessions?: OnlineSession[];
  messages?: OnlineMessage[];
  syncSeq?: number;
};

export type OnlineChannel = {
  channelID: string;
  finger: string;
  readonly listCalls: number;
  readonly syncCalls: number;
  readonly sentMessages: SentMessageRecord[];
  addMessage: (message: OnlineMessage) => void;
  addSession: (session: OnlineSession) => void;
  setDirectory: (snapshot: { seq?: number; contacts?: OnlineContact[]; groups?: OnlineGroup[] }) => void;
  close: () => Promise<void>;
};

const YAMUX_DATA = 0;
const YAMUX_WINDOW_UPDATE = 1;
const YAMUX_PING = 2;
const YAMUX_SYN = 1;
const YAMUX_ACK = 2;
const YAMUX_FIN = 4;

function encodeWebSocketFrame(opcode: number, payload: Buffer): Buffer {
  const mask = randomBytes(4);
  const length = payload.length;
  let header: Buffer;
  if (length < 126) {
    header = Buffer.alloc(6);
    header[0] = 0x80 | opcode;
    header[1] = 0x80 | length;
    mask.copy(header, 2);
  } else if (length < 65536) {
    header = Buffer.alloc(8);
    header[0] = 0x80 | opcode;
    header[1] = 0x80 | 126;
    header.writeUInt16BE(length, 2);
    mask.copy(header, 4);
  } else {
    header = Buffer.alloc(14);
    header[0] = 0x80 | opcode;
    header[1] = 0x80 | 127;
    header.writeBigUInt64BE(BigInt(length), 2);
    mask.copy(header, 10);
  }
  const masked = Buffer.alloc(length);
  for (let index = 0; index < length; index++) {
    masked[index] = payload[index] ^ mask[index & 3];
  }
  return Buffer.concat([header, masked]);
}

function encodeYamuxFrame(type: number, flags: number, streamID: number, length: number, payload?: Buffer): Buffer {
  const header = Buffer.alloc(12);
  header[0] = 0;
  header[1] = type;
  header.writeUInt16BE(flags, 2);
  header.writeUInt32BE(streamID, 4);
  header.writeUInt32BE(length, 8);
  return payload && payload.length > 0 ? Buffer.concat([header, payload]) : header;
}

function parseHTTPRequest(buffer: Buffer): { method: string; path: string; body: string } | undefined {
  const separator = buffer.indexOf("\r\n\r\n");
  if (separator < 0) return undefined;
  const head = buffer.subarray(0, separator).toString("utf8");
  const lines = head.split("\r\n");
  const [method, path] = lines[0].split(" ");
  let contentLength = 0;
  for (let index = 1; index < lines.length; index++) {
    const colon = lines[index].indexOf(":");
    if (colon < 0) continue;
    if (lines[index].slice(0, colon).trim().toLowerCase() === "content-length") {
      contentLength = Number.parseInt(lines[index].slice(colon + 1).trim(), 10) || 0;
    }
  }
  const bodyStart = separator + 4;
  if (buffer.length < bodyStart + contentLength) return undefined;
  return {
    method,
    path,
    body: buffer.subarray(bodyStart, bodyStart + contentLength).toString("utf8"),
  };
}

function buildJSONHTTPResponse(status: number, reason: string, body: unknown): Buffer {
  const json = Buffer.from(JSON.stringify(body), "utf8");
  const head = `HTTP/1.1 ${status} ${reason}\r\nContent-Type: application/json\r\nContent-Length: ${json.length}\r\nConnection: close\r\n\r\n`;
  return Buffer.concat([Buffer.from(head, "utf8"), json]);
}

function buildSSEHTTPResponse(frames: Array<{ event: string; data: unknown }>): Buffer {
  const chunks = frames.map((frame, index) => `id: ${index + 1}\nevent: ${frame.event}\ndata: ${JSON.stringify(frame.data)}\n\n`);
  const payload = Buffer.from(chunks.join(""), "utf8");
  const head = `HTTP/1.1 200 OK\r\nContent-Type: text/event-stream\r\nCache-Control: no-cache\r\nContent-Length: ${payload.length}\r\nConnection: close\r\n\r\n`;
  return Buffer.concat([Buffer.from(head, "utf8"), payload]);
}

function normalizeContact(contact: OnlineContact): Record<string, unknown> {
  const displayName = contact.displayName ?? contact.name;
  return {
    id: contact.id,
    name: contact.name,
    displayName,
    sortName: contact.sortName ?? displayName,
    remark: contact.remark ?? "",
    avatarURL: contact.avatarURL ?? "",
    phones: contact.phones ?? [],
    emails: contact.emails ?? [],
    company: contact.company ?? "",
    department: contact.department ?? "",
    job: contact.job ?? "",
    signature: contact.signature ?? "",
    country: contact.country ?? "",
    province: contact.province ?? "",
    city: contact.city ?? "",
    isContact: contact.isContact ?? true,
    labels: contact.labels ?? [],
  };
}

function normalizeGroup(group: OnlineGroup): Record<string, unknown> {
  const displayName = group.displayName ?? group.name;
  return {
    id: group.id,
    name: group.name,
    displayName,
    sortName: group.sortName ?? displayName,
    remark: group.remark ?? "",
    avatarURL: group.avatarURL ?? "",
    announcement: group.announcement ?? "",
    ownerID: group.ownerID ?? "",
    members: (group.members ?? []).map(member => {
      const memberDisplay = member.displayName ?? member.name ?? member.contactID;
      return {
        contactID: member.contactID,
        name: member.name ?? memberDisplay,
        displayName: memberDisplay,
        sortName: member.sortName ?? memberDisplay,
        remark: member.remark ?? "",
        nickName: member.nickName ?? "",
      };
    }),
  };
}

function normalizeSession(session: OnlineSession): Record<string, unknown> {
  return {
    id: session.id,
    name: session.name,
    contactID: session.contactID ?? "",
    groupID: session.groupID ?? "",
    content: session.content ?? "",
    ...(session.lastMessageTime ? { lastMessageTime: session.lastMessageTime } : {}),
  };
}

/** Connects a zero-network RFC 6455 + yamux v0 online Channel supporting t3 directory sync, sessions, and messages. */
export async function connectOnlineChannel(
  origin: string,
  adminKey: string,
  channelID: string,
  finger: string,
  options: OnlineChannelOptions = {},
): Promise<OnlineChannel> {
  const target = new URL(origin);
  const selfID = options.selfID ?? "self";
  const selfName = options.selfName ?? "Self";
  let contacts: OnlineContact[] = [...(options.contacts ?? [])];
  let groups: OnlineGroup[] = [...(options.groups ?? [])];
  const sessions: OnlineSession[] = [...(options.sessions ?? [])];
  const messages: OnlineMessage[] = [...(options.messages ?? [])];
  const sentMessages: SentMessageRecord[] = [];
  let syncSeq = options.syncSeq ?? 1;
  let listCalls = 0;
  let syncCalls = 0;
  let sendSeq = 0;
  const socket = net.connect({ host: target.hostname, port: Number(target.port) });
  let upgraded = false;
  let rawBuffer = Buffer.alloc(0);
  let yamuxBuffer = Buffer.alloc(0);
  const streams = new Map<number, { buffer: Buffer; responded: boolean }>();

  const sendYamux = (type: number, flags: number, streamID: number, length: number, payload?: Buffer) => {
    if (socket.destroyed) return;
    socket.write(encodeWebSocketFrame(0x02, encodeYamuxFrame(type, flags, streamID, length, payload)));
  };

  const handleStreamHTTP = (streamID: number, request: { method: string; path: string; body: string }) => {
    let response: Buffer;
    if (request.method === "GET" && request.path === "/tools") {
      response = buildJSONHTTPResponse(200, "OK", {
        code: "ok",
        data: {
          items: [
            { name: "sync.pull", readOnly: true, stream: true },
            { name: "contact.get", readOnly: true },
            { name: "group.get", readOnly: true },
            { name: "session.list", readOnly: true },
            { name: "session.get", readOnly: true },
            { name: "message.list", readOnly: true },
            { name: "message.get", readOnly: true },
            { name: "message.send", readOnly: false, stream: true },
          ],
        },
      });
    } else if (request.method === "POST" && request.path === "/call") {
      const call = JSON.parse(request.body) as {
        name?: string;
        stream?: boolean;
        arguments?: {
          sessionID?: string;
          messageID?: string;
          contactID?: string;
          groupID?: string;
          filter?: { contactID?: string; groupID?: string };
          contents?: Array<{ type: string; content: string }>;
        };
      };
      if (call.name === "sync.pull") {
        syncCalls += 1;
        const memberRefs = groups.reduce((sum, group) => sum + (group.members?.length ?? 0), 0);
        const frames: Array<{ event: string; data: unknown }> = [{ event: "sync.header", data: { seq: syncSeq } }];
        for (const contact of contacts) {
          frames.push({ event: "sync.contact", data: normalizeContact(contact) });
        }
        for (const group of groups) {
          frames.push({ event: "sync.group", data: normalizeGroup(group) });
        }
        frames.push({
          event: "sync.trailer",
          data: {
            seq: syncSeq,
            contacts: contacts.length,
            groups: groups.length,
            memberRefs,
          },
        });
        frames.push({ event: "done", data: {} });
        response = buildSSEHTTPResponse(frames);
      } else if (call.name === "contact.get") {
        const found = contacts.find(item => item.id === call.arguments?.contactID);
        response = found
          ? buildJSONHTTPResponse(200, "OK", { code: "ok", data: normalizeContact(found) })
          : buildJSONHTTPResponse(404, "Not Found", { code: "common.not_found", message: "contact not found" });
      } else if (call.name === "group.get") {
        const found = groups.find(item => item.id === call.arguments?.groupID);
        response = found
          ? buildJSONHTTPResponse(200, "OK", { code: "ok", data: normalizeGroup(found) })
          : buildJSONHTTPResponse(404, "Not Found", { code: "common.not_found", message: "group not found" });
      } else if (call.name === "session.list") {
        const filter = call.arguments?.filter;
        const matched = sessions.filter(item => {
          if (filter?.contactID && item.contactID !== filter.contactID) return false;
          if (filter?.groupID && item.groupID !== filter.groupID) return false;
          return true;
        });
        response = buildJSONHTTPResponse(200, "OK", {
          code: "ok",
          data: {
            items: matched.map(normalizeSession),
            pagination: { has_more_before: false, has_more_after: false },
          },
        });
      } else if (call.name === "session.get") {
        const found = sessions.find(item => item.id === call.arguments?.sessionID);
        response = found
          ? buildJSONHTTPResponse(200, "OK", { code: "ok", data: normalizeSession(found) })
          : buildJSONHTTPResponse(404, "Not Found", { code: "common.not_found", message: "session not found" });
      } else if (call.name === "message.list") {
        listCalls += 1;
        const sessionID = call.arguments?.sessionID;
        const matched = sessionID ? messages.filter(item => item.sessionID === sessionID) : messages;
        response = buildJSONHTTPResponse(200, "OK", {
          code: "ok",
          data: { items: matched, pagination: { has_more_before: false, has_more_after: false } },
        });
      } else if (call.name === "message.get") {
        const found = messages.find(item => item.sessionID === call.arguments?.sessionID && item.id === call.arguments?.messageID);
        response = found
          ? buildJSONHTTPResponse(200, "OK", { code: "ok", data: found })
          : buildJSONHTTPResponse(404, "Not Found", { code: "common.not_found", message: "message not found" });
      } else if (call.name === "message.send") {
        const sessionID = call.arguments?.sessionID ?? "";
        const contents = call.arguments?.contents ?? [];
        const created: OnlineMessage[] = contents.map(item => {
          sendSeq += 1;
          return {
            id: `sent_${sendSeq}`,
            sessionID,
            senderID: selfID,
            senderName: selfName,
            type: item.type || "text",
            content: item.content ?? "",
            time: new Date().toISOString(),
          };
        });
        for (const msg of created) {
          messages.push(msg);
        }
        sentMessages.push({ sessionID, contents, messages: created });
        const resultData = { messages: created };
        response = call.stream
          ? buildSSEHTTPResponse([
            { event: "sent", data: resultData },
            { event: "done", data: resultData },
          ])
          : buildJSONHTTPResponse(200, "OK", { code: "ok", data: resultData });
      } else {
        response = buildJSONHTTPResponse(404, "Not Found", { code: "channel.tool_not_found", message: "unsupported tool" });
      }
    } else {
      response = buildJSONHTTPResponse(404, "Not Found", { code: "common.not_found", message: "not found" });
    }
    sendYamux(YAMUX_DATA, YAMUX_FIN, streamID, response.length, response);
  };

  const processYamux = () => {
    while (yamuxBuffer.length >= 12) {
      const type = yamuxBuffer[1];
      const flags = yamuxBuffer.readUInt16BE(2);
      const streamID = yamuxBuffer.readUInt32BE(4);
      const length = yamuxBuffer.readUInt32BE(8);
      const payloadSize = type === YAMUX_DATA ? length : 0;
      if (yamuxBuffer.length < 12 + payloadSize) return;
      const payload = payloadSize > 0 ? yamuxBuffer.subarray(12, 12 + payloadSize) : Buffer.alloc(0);
      yamuxBuffer = yamuxBuffer.subarray(12 + payloadSize);

      if (type === YAMUX_PING) {
        if ((flags & YAMUX_SYN) !== 0) sendYamux(YAMUX_PING, YAMUX_ACK, 0, length);
        continue;
      }
      if (type !== YAMUX_DATA && type !== YAMUX_WINDOW_UPDATE) continue;
      if ((flags & YAMUX_SYN) !== 0 && !streams.has(streamID)) {
        streams.set(streamID, { buffer: Buffer.alloc(0), responded: false });
        sendYamux(YAMUX_WINDOW_UPDATE, YAMUX_ACK, streamID, 0);
      }
      const stream = streams.get(streamID);
      if (!stream) continue;
      if (type === YAMUX_DATA && payload.length > 0) {
        stream.buffer = Buffer.concat([stream.buffer, payload]);
        sendYamux(YAMUX_WINDOW_UPDATE, 0, streamID, payload.length);
        if (!stream.responded) {
          const parsed = parseHTTPRequest(stream.buffer);
          if (parsed) {
            stream.responded = true;
            handleStreamHTTP(streamID, parsed);
          }
        }
      }
      if ((flags & YAMUX_FIN) !== 0) {
        streams.delete(streamID);
      }
    }
  };

  const processWebSocket = () => {
    while (rawBuffer.length >= 2) {
      const opcode = rawBuffer[0] & 0x0f;
      const masked = (rawBuffer[1] & 0x80) !== 0;
      let length = rawBuffer[1] & 0x7f;
      let offset = 2;
      if (length === 126) {
        if (rawBuffer.length < 4) return;
        length = rawBuffer.readUInt16BE(2);
        offset = 4;
      } else if (length === 127) {
        if (rawBuffer.length < 10) return;
        length = Number(rawBuffer.readBigUInt64BE(2));
        offset = 10;
      }
      const maskSize = masked ? 4 : 0;
      if (rawBuffer.length < offset + maskSize + length) return;
      const payload = Buffer.from(rawBuffer.subarray(offset + maskSize, offset + maskSize + length));
      if (masked) {
        const mask = rawBuffer.subarray(offset, offset + 4);
        for (let index = 0; index < payload.length; index++) payload[index] ^= mask[index & 3];
      }
      rawBuffer = rawBuffer.subarray(offset + maskSize + length);

      if (opcode === 0x09) {
        socket.write(encodeWebSocketFrame(0x0a, payload));
      } else if (opcode === 0x08) {
        socket.end();
        return;
      } else if (opcode === 0x02 || opcode === 0x00) {
        yamuxBuffer = Buffer.concat([yamuxBuffer, payload]);
        processYamux();
      }
    }
  };

  await new Promise<void>((resolve, reject) => {
    const onError = (err: Error) => reject(err);
    socket.once("error", onError);
    socket.once("connect", () => {
      const wsKey = randomBytes(16).toString("base64");
      socket.write(
        [
          "GET /api/channel/tunnel HTTP/1.1",
          `Host: ${target.host}`,
          "Connection: Upgrade",
          "Upgrade: websocket",
          "Sec-WebSocket-Version: 13",
          `Sec-WebSocket-Key: ${wsKey}`,
          `Authorization: Bearer ${adminKey}`,
          `X-Channel-ID: ${channelID}`,
          `X-Finger: ${finger}`,
          "",
          "",
        ].join("\r\n"),
      );
    });
    socket.on("data", (chunk: Buffer) => {
      rawBuffer = Buffer.concat([rawBuffer, chunk]);
      if (!upgraded) {
        const separator = rawBuffer.indexOf("\r\n\r\n");
        if (separator < 0) return;
        const head = rawBuffer.subarray(0, separator).toString("utf8");
        rawBuffer = rawBuffer.subarray(separator + 4);
        if (!head.startsWith("HTTP/1.1 101")) {
          socket.destroy();
          reject(new Error(`Channel tunnel upgrade failed: ${head.split("\r\n")[0]}`));
          return;
        }
        upgraded = true;
        socket.off("error", onError);
        resolve();
      }
      processWebSocket();
    });
  });

  return {
    channelID,
    finger,
    get listCalls() {
      return listCalls;
    },
    get syncCalls() {
      return syncCalls;
    },
    get sentMessages() {
      return sentMessages;
    },
    addMessage(message: OnlineMessage) {
      messages.push(message);
    },
    addSession(session: OnlineSession) {
      sessions.push(session);
    },
    setDirectory(snapshot: { seq?: number; contacts?: OnlineContact[]; groups?: OnlineGroup[] }) {
      if (snapshot.seq !== undefined) syncSeq = snapshot.seq;
      if (snapshot.contacts !== undefined) contacts = [...snapshot.contacts];
      if (snapshot.groups !== undefined) groups = [...snapshot.groups];
    },
    async close() {
      if (socket.destroyed) return;
      await new Promise<void>(resolve => {
        socket.once("close", () => resolve());
        socket.end(encodeWebSocketFrame(0x08, Buffer.alloc(0)));
        socket.destroy();
      });
    },
  };
}
