import { describe, expect, it } from "vitest";
import { cn, externalHref, externalNavigationHref, formatBytes, fileHref, initials, mediaHref, parseTime } from "./utils";

describe("cn", () => {
  it("resolves rounded-chip against other custom radius tokens in both directions", () => {
    expect(cn("rounded-chip", "rounded-control")).toBe("rounded-control");
    expect(cn("rounded-control", "rounded-chip")).toBe("rounded-chip");
  });
});

describe("initials", () => {
  it("skips surrounding punctuation and bracketed numeric tags before choosing a readable initial", () => {
    expect(initials("【7769】迷住团购群")).toBe("迷");
    expect(initials("[77] Alice")).toBe("77");
    expect(initials("!!Alice!!")).toBe("AL");
    expect(initials("【!!!】")).toBe("?");
  });
});

describe("fileHref", () => {
  it("maps global file references to the public file route", () => {
    expect(fileHref({ url: "media://file_0000000000e008000000000000" })).toBe("/files/file_0000000000e008000000000000");
  });

  it("mirrors the reference under /files and keeps descriptions", () => {
    expect(fileHref({ url: "media://file_0000000000e008000000000012/photo.jpg?quality=h" })).toBe("/files/file_0000000000e008000000000012/photo.jpg?quality=h");
    expect(fileHref({ url: "media://file_0000000000e008000000000012.jpg" })).toBe("/files/file_0000000000e008000000000012.jpg");
    expect(fileHref({ url: "media://file_0000000000e008000000000000/%E5%9B%BE.png" })).toBe("/files/file_0000000000e008000000000000/%E5%9B%BE.png");
  });

  it("rejects channel keys that would add path segments", () => {
    expect(fileHref({ url: "media://file_0000000000e008000000000013/B/C" })).toBeUndefined();
    expect(fileHref({ url: "media://channel/" })).toBeUndefined();
  });

  it("rejects public HTTP(S) URLs as file references and refuses other schemes", () => {
    expect(fileHref({ url: "https://example.com/a.png" })).toBeUndefined();
    expect(fileHref({ url: "javascript:alert(1)" })).toBeUndefined();
  });
});

describe("mediaHref", () => {
  it("maps media:// to /files and keeps public HTTP(S) as is", () => {
    expect(mediaHref("media://file_0000000000e008000000000000")).toBe("/files/file_0000000000e008000000000000");
    expect(mediaHref("https://cdn.example.com/a.png?x=1")).toBe("https://cdn.example.com/a.png?x=1");
    expect(mediaHref("http://cdn.example.com/a.png")).toBe("http://cdn.example.com/a.png");
  });

  it("rejects credentials, fragments and other schemes", () => {
    expect(mediaHref("https://u:p@cdn.example.com/a.png")).toBeUndefined();
    expect(mediaHref("https://cdn.example.com/a.png#x")).toBeUndefined();
    expect(mediaHref("javascript:alert(1)")).toBeUndefined();
    expect(mediaHref("/local/a.png")).toBeUndefined();
    expect(mediaHref("")).toBeUndefined();
  });
});

describe("externalNavigationHref", () => {
  it("accepts HTTP(S) URLs with fragments while externalHref still rejects them", () => {
    const confirm = "https://example.com/device/confirm#id=dev_1&secret=sec_1";
    expect(externalNavigationHref(confirm)).toBe(confirm);
    expect(externalNavigationHref("http://127.0.0.1:8080/login#state=ok")).toBe("http://127.0.0.1:8080/login#state=ok");
    expect(externalHref(confirm)).toBeUndefined();
  });

  it("rejects unsafe schemes, credentials, empty hosts and control characters", () => {
    expect(externalNavigationHref("javascript:alert(1)")).toBeUndefined();
    expect(externalNavigationHref("file:///etc/passwd")).toBeUndefined();
    expect(externalNavigationHref("https://user:pass@example.com/a")).toBeUndefined();
    expect(externalNavigationHref("https://example.com/a\nb")).toBeUndefined();
    expect(externalNavigationHref("https://example.com/a b")).toBeUndefined();
    expect(externalNavigationHref("https://")).toBeUndefined();
    expect(externalNavigationHref("")).toBeUndefined();
  });
});

describe("parseTime", () => {
  it("treats empty and Go zero times as unknown", () => {
    expect(parseTime("")).toBeUndefined();
    expect(parseTime("0001-01-01T00:00:00Z")).toBeUndefined();
    expect(parseTime("2025-01-02T03:04:05+08:00")).toBeInstanceOf(Date);
    expect(parseTime("2025-01-02T03:04:05+08:00")?.toISOString()).toBe("2025-01-01T19:04:05.000Z");
  });
});

describe("formatBytes", () => {
  it("formats sizes", () => {
    expect(formatBytes(0)).toBe("0 B");
    expect(formatBytes(1536)).toBe("1.5 KB");
    expect(formatBytes(50 * 1024 * 1024)).toBe("50 MB");
  });
});
