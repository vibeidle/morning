import { describe, expect, it } from "vitest";
import { payloadOf, PAYLOAD_LIMITS } from "./message-payload";
import { resolveSessionChatType, sessionPayloadOf } from "./session-payload";
import { buildEntitySegments, shiftEntities } from "./rich-entities";
import { extractMediaCaption, formatSelectionMarkdown, formatSelectionText, withoutQuote } from "./message-text";
import { buildTimelineRows, computeUnreadAnchorID, enrichedMediaOf } from "./timeline";
import { claimPlayback, isActivePlayback, isPlaybackAbortError, releasePlayback, stopAllPlayback } from "./media-playback";
import type { Message } from "./api";

const FILE_REF = "media://file_01jqrt5cy4e008000000000001.jpg";
const FILE_REF_2 = "media://file_01jqrt5cy4e008000000000002.jpg";

function makeMessage(overrides: Partial<Message> = {}): Message {
  return {
    id: "m1",
    channelID: "ch1",
    sessionID: "s1",
    senderID: "u1",
    senderName: "Alice",
    isSelf: false,
    time: "2026-12-30T10:00:00Z",
    type: "text",
    content: "hello",
    ...overrides,
  };
}

describe("message-payload tolerant parsing & security", () => {
  it("keeps valid siblings when another field is malformed", () => {
    const parsed = payloadOf({
      quote: { messageID: "m0", senderName: "Bob", content: "hi" },
      poll: { question: "bad", options: "not-array" },
      reactions: [{ emoji: "+1", count: 3, chosen: true }, { count: 0 }],
      meta: { delivery: "unknown_status", albumID: "alb1", editedAt: "2026-12-30T10:01:00Z" },
    });
    expect(parsed.quote?.messageID).toBe("m0");
    expect(parsed.poll).toBeUndefined();
    expect(parsed.reactions).toHaveLength(1);
    expect(parsed.meta?.delivery).toBeUndefined();
    expect(parsed.meta?.albumID).toBe("alb1");
  });

  it("enforces media:// on link.thumbnail and new image fields while allowing http(s) on contact.avatar", () => {
    const parsed = payloadOf({
      link: {
        url: "https://example.com/v",
        title: "Clip",
        kind: "video",
        thumbnail: "https://thirdparty.example/cover.jpg",
        icon: "https://thirdparty.example/icon.png",
        author: { name: "Creator", avatar: FILE_REF },
      },
      contact: {
        name: "Alice",
        avatar: "https://cdn.example.com/a.jpg",
      },
      quote: {
        messageID: "m0",
        thumbnail: "javascript:alert(1)",
      },
    });
    expect(parsed.link?.thumbnail).toBeUndefined();
    expect(parsed.link?.icon).toBeUndefined();
    expect(parsed.link?.author?.avatar).toBe(FILE_REF);
    expect(parsed.contact?.avatar).toBe("https://cdn.example.com/a.jpg");
    expect(parsed.quote?.thumbnail).toBeUndefined();
  });

  it("downsamples long waveforms to 48 peak samples and caps entity/reaction arrays", () => {
    const longWave = Array.from({ length: 120 }, (_, i) => i % 101);
    const parsed = payloadOf({
      mediaHints: [{ waveform: longWave, presentation: "note", spoiler: true }],
      entities: Array.from({ length: 1050 }, () => ({ type: "bold", offset: 0, length: 1 })),
    });
    expect(parsed.mediaHints?.[0].waveform).toHaveLength(PAYLOAD_LIMITS.waveform);
    expect(parsed.entities).toHaveLength(PAYLOAD_LIMITS.entities);
  });
});

describe("session-payload", () => {
  it("resolves default chatType from groupID and validates pinned messages", () => {
    expect(resolveSessionChatType({ groupID: "g1" })).toBe("group");
    expect(resolveSessionChatType({ groupID: "" })).toBe("direct");
    expect(resolveSessionChatType({ groupID: "g1", payload: { chatType: "channel" } })).toBe("channel");
    const sp = sessionPayloadOf({
      unreadCount: 5,
      archived: true,
      pinnedMessages: [{ messageID: "m1", content: "Pin 1" }, { content: "missing id" }],
    });
    expect(sp.unreadCount).toBe(5);
    expect(sp.archived).toBe(true);
    expect(sp.pinnedMessages).toHaveLength(1);
  });
});

describe("rich-entities & withoutQuote offset shifting", () => {
  it("preserves CRLF and shifts UTF-16 offsets accurately across emoji and CJK extension B", () => {
    const raw = "> [Quote|Alice]\r\n> hello\r\n\r\n\uD83D\uDE80 \uD840\uDC00 bold text";
    const stripped = withoutQuote(raw, { senderName: "Alice", content: "hello" });
    expect(stripped.text).toBe("\uD83D\uDE80 \uD840\uDC00 bold text");
    const boldOffset = raw.indexOf("bold");
    const shifted = shiftEntities([{ type: "bold", offset: boldOffset, length: 4 }], stripped.strippedOffset, stripped.text);
    expect(shifted).toEqual([{ type: "bold", offset: 6, length: 4 }]);

    const segs = buildEntitySegments(stripped.text, shifted, "text");
    expect(segs.some((s) => s.text === "bold" && s.entities.some((e) => e.type === "bold"))).toBe(true);
    expect(segs.some((s) => s.text === "text" && s.entities.some((e) => e.type === "__quote_highlight"))).toBe(true);
  });

  it("drops entities that split a surrogate pair", () => {
    const text = "\uD83D\uDE80hi";
    const segs = buildEntitySegments(text, [{ type: "bold", offset: 1, length: 2 }]);
    expect(segs).toEqual([{ start: 0, end: text.length, text, entities: [] }]);
  });
});

describe("extractMediaCaption", () => {
  it("drops Douyin placeholder bracket labels and Render media/transcript lines while keeping real multiline captions", () => {
    expect(extractMediaCaption("[图片]", [{ url: FILE_REF, type: "image" }], {}).text).toBe("");
    const renderOut = `![Image](${FILE_REF})\nReal caption line\nTranscript: line one\nline two`;
    expect(
      extractMediaCaption(renderOut, [{ url: FILE_REF, type: "voice" }], { transcript: "line one\nline two" }).text,
    ).toBe("Real caption line");
    const multiWithBracket = "[重要]\n请明天前确认";
    expect(extractMediaCaption(multiWithBracket, [{ url: FILE_REF, type: "image" }], {}).text).toBe(multiWithBracket);
  });
});

describe("timeline album grouping, mediaHints binding, and unread divider", () => {
  it("binds mediaHints before cover removal so indexes never shift", () => {
    const msg = makeMessage({
      type: "mixed",
      media: [
        { url: FILE_REF, type: "image" },
        { url: FILE_REF_2, type: "video", thumbnail: FILE_REF },
      ],
      payload: {
        mediaHints: [{}, { presentation: "note", spoiler: true }],
      },
    });
    const media = enrichedMediaOf(msg);
    expect(media).toHaveLength(1);
    expect(media[0].media.type).toBe("video");
    expect(media[0].hint?.presentation).toBe("note");
    expect(media[0].hint?.spoiler).toBe(true);
  });

  it("keeps album key stable across prepend, live append, and split segments", () => {
    const m1 = makeMessage({
      id: "m1",
      type: "image",
      media: [{ url: FILE_REF, type: "image" }],
      payload: { meta: { albumID: "a1" } },
    });
    const m2 = makeMessage({
      id: "m2",
      type: "image",
      media: [{ url: FILE_REF_2, type: "image" }],
      payload: { meta: { albumID: "a1" } },
    });
    const m0 = makeMessage({
      id: "m0",
      type: "image",
      media: [{ url: FILE_REF, type: "image" }],
      payload: { meta: { albumID: "a1" } },
    });
    const r1 = buildTimelineRows([m1]);
    expect(r1.rows[0].key).toBe("album:u1:a1");
    const r2 = buildTimelineRows([m1, m2], { prevAlbumKeyByMessageID: r1.albumKeyByMessageID });
    expect(r2.rows).toHaveLength(1);
    expect(r2.rows[0].key).toBe("album:u1:a1");
    const r3 = buildTimelineRows([m0, m1, m2], { prevAlbumKeyByMessageID: r2.albumKeyByMessageID });
    expect(r3.rows).toHaveLength(1);
    expect(r3.rows[0].key).toBe("album:u1:a1");
  });

  it("computes unread anchor from lastReadMessageID or unreadCount", () => {
    const msgs = [
      makeMessage({ id: "m1" }),
      makeMessage({ id: "m2" }),
      makeMessage({ id: "m3" }),
    ];
    expect(computeUnreadAnchorID(msgs, { lastReadMessageID: "m1" })).toBe("m2");
    expect(computeUnreadAnchorID(msgs, { unreadCount: 2 })).toBe("m2");
    expect(computeUnreadAnchorID(msgs, { unreadCount: 10 })).toBeUndefined();
  });

  it("formats selected messages for plain text and markdown copy", () => {
    const msgs = [makeMessage({ id: "m1", senderName: "Alice", content: "hi" })];
    expect(formatSelectionText(msgs, () => "10:00")).toBe("Alice 10:00\nhi");
    expect(formatSelectionMarkdown(msgs, () => "10:00")).toBe("**Alice** (10:00)\nhi");
  });
});

describe("media-playback exclusive coordinator", () => {
  it("pauses prior holder and ignores stale token release", () => {
    stopAllPlayback();
    let pausedA = 0;
    let pausedB = 0;
    const tokA = claimPlayback("a", () => {
      pausedA += 1;
    });
    expect(isActivePlayback("a", tokA)).toBe(true);
    const tokB = claimPlayback("b", () => {
      pausedB += 1;
    });
    expect(pausedA).toBe(1);
    expect(isActivePlayback("a", tokA)).toBe(false);
    expect(isActivePlayback("b", tokB)).toBe(true);
    releasePlayback("a", tokA);
    expect(isActivePlayback("b", tokB)).toBe(true);
    releasePlayback("b", tokB);
    expect(isActivePlayback("b", tokB)).toBe(false);
    expect(pausedB).toBe(0);
    expect(isPlaybackAbortError(Object.assign(new Error("aborted"), { name: "AbortError" }))).toBe(true);
  });
});
