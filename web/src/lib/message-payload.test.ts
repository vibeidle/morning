import { describe, expect, it } from "vitest";
import { durationText, hostOf, httpURL, mediaReference, payloadOf, tileOf } from "./message-payload";

describe("payloadOf", () => {
  it("reads the standard fields", () => {
    const payload = payloadOf({
      quote: { messageID: "m_1", senderName: "Bob", type: "text", content: "123" },
      link: { url: "https://example.com/a", title: "标题", source: "Article", thumbnail: "media://file_0000000000e008000000000014" },
      location: { latitude: 31.23, longitude: 121.47, name: "某地" },
      contact: { contactID: "c1", name: "Alice" },
      forward: { title: "记录" },
      transcript: "测试",
    });
    expect(payload.quote?.messageID).toBe("m_1");
    expect(payload.link?.source).toBe("Article");
    expect(payload.link?.thumbnail).toBe("media://file_0000000000e008000000000014");
    expect(payload.location?.latitude).toBe(31.23);
    expect(payload.contact?.contactID).toBe("c1");
    expect(payload.forward?.title).toBe("记录");
    expect(payload.transcript).toBe("测试");
  });

  it("ignores absent, malformed and out-of-range fields", () => {
    expect(payloadOf(undefined)).toEqual({});
    expect(payloadOf("nope")).toEqual({});
    expect(payloadOf({ location: { latitude: 95, longitude: 181 } }).location).toEqual({ latitude: undefined, longitude: undefined, name: undefined, address: undefined, scale: undefined });
    expect(payloadOf({ location: "某地" }).location).toBeUndefined();
    expect(payloadOf({ forward: { items: ["nope", 3] } }).forward).toEqual({ title: undefined });
  });

  it("accepts only absolute HTTP(S) links", () => {
    expect(payloadOf({ link: { url: "javascript:alert(1)", title: "x" } }).link?.url).toBeUndefined();
    expect(payloadOf({ link: { url: "/relative", title: "x" } }).link?.url).toBeUndefined();
    expect(payloadOf({ link: { url: "http://example.com/", title: "x" } }).link?.url).toBe("http://example.com/");
  });

  it("accepts only the two stable media reference forms", () => {
    expect(mediaReference("media://file_0000000000e008000000000015")).toBe("media://file_0000000000e008000000000015");
    expect(mediaReference("media://file_0000000000e008000000000000")).toBe("media://file_0000000000e008000000000000");
    expect(mediaReference("media://file_0000000000e008000000000016/b/c")).toBeUndefined();
    expect(mediaReference("https://cdn.example.com/a.gif")).toBeUndefined();
    expect(mediaReference(undefined)).toBeUndefined();
  });

  it("keeps a missing thumbnail out of the thumbnail slot", () => {
    expect(payloadOf({ link: { url: "https://example.com/", thumbnail: "https://cdn.example.com/t.png" } }).link?.thumbnail).toBeUndefined();
  });
});

describe("helpers", () => {
  it("formats a duration as m:ss", () => {
    expect(durationText(3200)).toBe("0:03");
    expect(durationText(90000)).toBe("1:30");
    expect(durationText(0)).toBeUndefined();
    expect(durationText(undefined)).toBeUndefined();
  });

  it("accepts only HTTP(S) for opening links", () => {
    expect(httpURL("https://example.com/")).toBe("https://example.com/");
    expect(httpURL("mailto:a@b.c")).toBeUndefined();
    expect(httpURL(undefined)).toBeUndefined();
  });

  it("shows a URL by host", () => {
    expect(hostOf("https://news.example.com/p?id=1")).toBe("news.example.com");
    expect(hostOf("not a url")).toBe("not a url");
  });

  it("matches the OSM slippy-map tile for a point", () => {
    const t = tileOf(31.2304, 121.4737, 15);
    expect(Math.floor(t.x)).toBe(27440);
    expect(Math.floor(t.y)).toBe(13389);
  });
});
