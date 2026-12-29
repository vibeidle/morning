// @vitest-environment jsdom
import { messageText } from "@/locales/message";
import { formatMessage } from "@/locales/format-message";
import { chooseLocale } from "@/locales/locale-state";
import { readFileSync } from "node:fs";
import { act, cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { beforeEach, afterEach, describe, expect, it, vi } from "vitest";
import type { Payload } from "@/lib/message-payload";
import type { Message } from "@/lib/api";
import { shouldGroupMessages as shouldGroup } from "@/lib/timeline";
import { MessageRow as MessageItem } from "./conversation";

beforeEach(() => chooseLocale("zh-Hans"));

const base: Message = { id: "m1", channelID: "ch_1", sessionID: "s1", senderID: "alice", senderName: "Alice", type: "text", time: "2026-10-07T08:00:00Z" };
const image = (url = "media://file_0000000000e008000000000000"): Message => ({ ...base, type: "image", content: "", media: [{ url, type: "image", name: "photo.png" }] });
const playVideo = (name: string, details?: string) => formatMessage(messageText.playVideo, { name, details: details ? formatMessage(messageText.mediaDetails, { details }) : "" });
const viewImage = (name: string) => formatMessage(messageText.viewFullImage, { name });
const videoControl = () => new RegExp(playVideo(""));
const imageControl = () => new RegExp(viewImage(""));

type RendererFixture = { name: string; type: string; sourceContent: string; content: string; media?: Message["media"]; payload?: Payload };
const rendererFixtures: RendererFixture[] = JSON.parse(readFileSync("../pkg/channel/content/testdata/render.json", "utf8"));
function rendererCase(name: string): RendererFixture {
  const fixture = rendererFixtures.find((item) => item.name === name);
  if (!fixture) throw new Error(`Missing renderer fixture: ${name}`);
  return fixture;
}
function mediaURL(fixture: RendererFixture, index = 0): string {
  const url = fixture.media?.[index]?.url;
  if (!url) throw new Error(`Renderer fixture ${fixture.name} has no media ${index}`);
  return url;
}

afterEach(() => {
  cleanup();
  vi.useRealTimers();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

describe("MessageItem layout", () => {
  it("renders media without a text bubble or type badge", () => {
    render(<MessageItem message={image()} />);
    const img = screen.getByRole("img", { name: "photo.png" });
    expect(img.getAttribute("src")).toBe("/files/file_0000000000e008000000000000");
    expect(screen.queryByText("image")).toBeNull();
  });

  it("accepts a media reference carried in content", () => {
    render(<MessageItem message={{ ...base, type: "sticker", content: "media://file_0000000000e008000000000000" }} />);
    expect(screen.getByRole("img", { name: messageText.sticker }).getAttribute("src")).toBe("/files/file_0000000000e008000000000000");
  });

  it("labels media that has no readable reference", () => {
    render(<MessageItem message={{ ...base, type: "video", content: "" }} />);
    expect(screen.getByText(`[${messageText.video}]`)).toBeTruthy();
  });

  it("renders system and recall messages as centred notices", () => {
    render(
      <>
        <MessageItem message={{ ...base, id: "s", type: "system", content: "Bob 加入了群聊" }} />
        <MessageItem message={{ ...base, id: "r", type: "recall", content: "" }} />
      </>,
    );
    expect(screen.getByText("Bob 加入了群聊")).toBeTruthy();
    expect(screen.getByText("Alice 撤回了一条消息")).toBeTruthy();
    expect(screen.queryByText("Alice")).toBeNull();
  });

  it("renders a bare link in fallback text", async () => {
    render(<MessageItem message={{ ...base, type: "link", content: "季度报告 https://example.com/report" }} />);
    const link = await screen.findByRole("link", { name: "https://example.com/report" });
    expect(link.getAttribute("href")).toBe("https://example.com/report");
    expect(screen.getByText(/季度报告/)).toBeTruthy();
  });

  it("does not group a message after a notice", () => {
    expect(shouldGroup({ ...base, type: "system" }, base)).toBe(false);
    expect(shouldGroup(base, { ...base, id: "m2" })).toBe(true);
  });
});

describe("payload driven content", () => {
  it.each([
    {
      content: "> [引用|张三 2026-12-01T08:52:28Z]\n> 原文第一行\n> 原文第二行\n\n回复内容",
      sender: "张三",
      quote: "原文第一行\n原文第二行",
      reply: "回复内容",
    },
    {
      content: "[Quote|Alice]\nOriginal text\n\nReply text",
      sender: "Alice",
      quote: "Original text",
      reply: "Reply text",
    },
    {
      content: "[引用|张三 2026-12-01T08:52:28Z]\n独立引用正文",
      sender: "张三",
      quote: "独立引用正文",
      reply: "",
    },
  ])("parses inline quote content without a structured payload: $sender", async ({ content, sender, quote, reply }) => {
    const { container } = render(<MessageItem message={{ ...base, content }} />);
    const card = container.querySelector("blockquote")!;
    expect(card.textContent).toContain(sender);
    for (const line of quote.split("\n")) expect(card.textContent).toContain(line);
    expect(container.textContent).not.toContain("[引用|");
    expect(container.textContent).not.toContain("[Quote|");
    if (reply) {
      expect(await screen.findByText(reply)).toBeTruthy();
      expect(card.compareDocumentPosition(screen.getByText(reply)) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    } else {
      expect(card.textContent).toContain(quote);
    }
  });

  it("renders a reply quote inside its bubble and cleans nested RFC3339 quote attribution", async () => {
    const quoted = "[引用|John 2026-12-01T08:52:28Z]\nOriginal message\n> [引用|Bob 2026-12-01T09:52:28+01:00]\nSecond message";
    const { container } = render(<MessageItem message={{
      ...base,
      content: "Reply text",
      payload: { quote: { senderName: "Alice", content: quoted, type: "text" } },
    }} />);
    await screen.findByText("Reply text");
    const quote = container.querySelector("blockquote")!;
    expect(quote.parentElement?.textContent).toContain("Reply text");
    expect(quote.textContent).toContain("John:");
    expect(quote.textContent).toContain("Bob:");
    expect(quote.textContent).toContain("Original message");
    expect(quote.textContent).not.toMatch(/2026-12-01T|\[引用\|/);
  });

  it("renders a structured link card", () => {
    render(<MessageItem message={{ ...base, type: "link", payload: { link: { url: "https://news.example.com/p?id=1", title: "发布公告", description: "一段摘要", source: "Article" } } }} />);
    const link = screen.getByRole("link");
    expect(link.getAttribute("href")).toBe("https://news.example.com/p?id=1");
    expect(link.textContent).toContain("发布公告");
    expect(link.textContent).toContain("一段摘要");
    expect(link.textContent).toContain("Article · news.example.com");
  });

  it("routes a structured link thumbnail through the media proxy", () => {
    const { container } = render(<MessageItem message={{ ...base, type: "link", payload: { link: { url: "https://news.example.com/p", title: "标题", thumbnail: "media://file_0000000000e008000000000001" } } }} />);
    expect(container.querySelector("img")?.getAttribute("src")).toBe("/files/file_0000000000e008000000000001");
  });

  it("shows a structured location on an OpenStreetMap preview", () => {
    render(<MessageItem message={{ ...base, type: "location", payload: { location: { latitude: 31.2304, longitude: 121.4737, name: "某市中心广场", address: "某市某区" } } }} />);
    const link = screen.getByRole("link", { name: formatMessage(messageText.openInMap, { title: "某市中心广场" }) });
    expect(link.getAttribute("href")).toBe("https://www.openstreetmap.org/?mlat=31.2304&mlon=121.4737#map=16/31.2304/121.4737");
    const tiles = [...link.querySelectorAll("img")].map((i) => i.getAttribute("src"));
    expect(tiles).toContain("https://tile.openstreetmap.org/15/27440/13389.png");
    expect(link.textContent).toContain("© OpenStreetMap");
  });

  it("falls back to the place name when payload has no coordinates", () => {
    render(<MessageItem message={{ ...base, type: "location", payload: { location: { name: "某地" } } }} />);
    expect(screen.getByText("某地")).toBeTruthy();
    expect(screen.queryByRole("link")).toBeNull();
  });

  it("names a structured contact card", () => {
    render(<MessageItem message={{ ...base, type: "contact", payload: { contact: { contactID: "contact_alice", name: "Alice" } } }} />);
    const card = screen.getByText("contact_alice").closest("div")!;
    expect(card.textContent).toContain("Alice");
  });

  it("lists forwarded record previews and opens the modal viewer for full records", () => {
    const item = (i: number) => ({ senderName: `成员${i}`, time: `2026-09-24T18:${String(10 + i).padStart(2, "0")}:00Z`, type: "text", content: `消息 ${i}` });
    const { unmount } = render(<MessageItem message={{ ...base, type: "forward", submessages: [item(0), item(1)], payload: { forward: { title: "群聊的聊天记录" } } }} />);
    expect(screen.getByText("群聊的聊天记录")).toBeTruthy();
    expect(screen.getByText(/成员1/)).toBeTruthy();
    expect(screen.getByText("消息 1")).toBeTruthy();
    unmount();

    render(<MessageItem message={{ ...base, type: "forward", submessages: Array.from({ length: 9 }, (_, i) => item(i)), payload: { forward: { title: "记录" } } }} />);
    expect(screen.queryByText("成员8")).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: /打开合并转发详情|Open forwarded messages/i }));
    expect(screen.getByText("成员8")).toBeTruthy();
  });

  it("renders media inside a forwarded record modal", () => {
    render(
      <MessageItem
        message={{ ...base, type: "forward", submessages: [{ senderName: "甲", type: "image", media: [{ url: "media://file_0000000000e008000000000002", type: "image", name: "照片.jpg" }] }], payload: { forward: { title: "记录" } } }}
      />,
    );
    fireEvent.click(screen.getByRole("button", { name: /打开合并转发详情|Open forwarded messages/i }));
    expect(screen.getByRole("img", { name: "照片.jpg" }).getAttribute("src")).toBe("/files/file_0000000000e008000000000002");
  });

  it.each(["Quote", "Renamed label", "引用"])("shows the quote once with label %s", async (label) => {
    const fixture = rendererCase("image quote with a text reply");
    const content = fixture.content.replace(/^> \[[^|]*\|/, `> [${label}|`);
    const { container } = render(<MessageItem message={{ ...base, ...fixture, content, payload: { quote: { ...fixture.payload!.quote, time: undefined } } }} />);
    const reply = await screen.findByText("这么便宜");
    const quote = container.querySelector("blockquote")!;
    expect(container.querySelectorAll("blockquote").length).toBe(1);
    expect(quote.textContent).toContain("lx");
    expect(quote.compareDocumentPosition(reply) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    await waitFor(() => expect(quote.querySelector("img")).not.toBeNull());
    expect(container.querySelectorAll("img").length).toBe(1);
    expect(screen.queryByText(/media:\/\//)).toBeNull();
  });

  it("does not repeat quoted media as an attachment of a media reply", async () => {
    const { container } = render(<MessageItem message={{ ...base, ...rendererCase("image quote with an image reply") }} />);
    await waitFor(() => expect(container.querySelector("blockquote img")).not.toBeNull());
    expect(screen.getByRole("img", { name: "quoted" })).toBeTruthy();
    expect(screen.getByRole("img", { name: "reply" })).toBeTruthy();
    expect(container.querySelectorAll("img")).toHaveLength(2);
  });

  it("keeps content that has no quote block when payload has a quote", async () => {
    render(<MessageItem message={{ ...base, content: "回复一下", payload: { quote: { senderName: "Bob", type: "text", content: "123" } } }} />);
    expect(await screen.findByText("回复一下")).toBeTruthy();
    expect(await screen.findByText("123")).toBeTruthy();
  });

  it.each(["Original paragraph", "[Original|paragraph]"])("keeps body blockquote %s distinct from the structured quote", async (header) => {
    const { container } = render(<MessageItem message={{ ...base, content: `> ${header}\n> still original\n\nReply`, payload: { quote: { senderName: "Bob", type: "text" } } }} />);
    expect(await screen.findByText(/still original/)).toBeTruthy();
    expect(container.querySelectorAll("blockquote")).toHaveLength(2);
  });

  it.each(["Quote", "New header", "引用"])("removes the generated fallback quote with label %s without reading its labels", async (label) => {
    const fixture = rendererCase("quote with empty content");
    const content = fixture.content.replace(/^> \[[^|]*\|/, `> [${label}|`).replace("> [Voice]", "> [New fallback]");
    const { container } = render(<MessageItem message={{ ...base, ...fixture, content }} />);
    expect(await screen.findByText("Reply")).toBeTruthy();
    expect(container.querySelectorAll("blockquote")).toHaveLength(1);
    expect(screen.getByText(`[${messageText.audio}]`)).toBeTruthy();
  });

  it("keeps a source status block when the quoted snapshot has no body", async () => {
    const fixture = rendererCase("quote before a source status block");
    const { container } = render(<MessageItem message={{ ...base, ...fixture, content: fixture.sourceContent }} />);
    expect(await screen.findByText("Reply")).toBeTruthy();
    expect(container.textContent).toContain("[Pending]");
    expect(container.querySelectorAll("blockquote")).toHaveLength(2);
  });

  it.each([
    { header: "Support", content: "[Pending]" },
    { header: "Bob Support", content: "[Pending]" },
    { header: "Bob", content: "Different quote" },
  ])("keeps source content when quote facts differ: $header / $content", async ({ header, content }) => {
    const { container } = render(<MessageItem message={{ ...base, content: `> [Ticket|${header}]\n> [Pending]\n\nReply`, payload: { quote: { senderName: "Bob", type: "text", content } } }} />);
    expect(await screen.findByText("Reply")).toBeTruthy();
    expect(container.textContent).toContain("[Pending]");
    expect(container.querySelectorAll("blockquote")).toHaveLength(2);
  });

  it.each(["quote with empty content", "quote with escaped name", "quote with name and time but no content"])("matches structured attribution in generated fallback quotes: %s", async (name) => {
    const { container } = render(<MessageItem message={{ ...base, ...rendererCase(name) }} />);
    expect(await screen.findByText("Reply")).toBeTruthy();
    expect(container.querySelectorAll("blockquote")).toHaveLength(1);
    expect(screen.getByText(`[${messageText.audio}]`)).toBeTruthy();
  });

  it("keeps source content when the structured quote time differs", async () => {
    const { container } = render(<MessageItem message={{ ...base, content: "> [Ticket|Bob 2026-10-08T08:25:44Z]\n> [Pending]\n\nReply", payload: { quote: { senderName: "Bob", time: "2026-10-08T08:25:45Z", type: "voice" } } }} />);
    expect(await screen.findByText("Reply")).toBeTruthy();
    expect(container.textContent).toContain("[Pending]");
    expect(container.querySelectorAll("blockquote")).toHaveLength(2);
  });

  it("uses the quoted message type for media absent from the reply index", async () => {
    const { container } = render(<MessageItem message={{ ...base, content: "Reply", payload: { quote: { type: "voice", content: "![New label](media://file_0000000000e008000000000004)" } } }} />);
    await waitFor(() => expect(container.querySelector("blockquote audio")?.getAttribute("src")).toBe("/files/file_0000000000e008000000000004"));
    expect(container.querySelector("img")).toBeNull();
  });

  it("uses a forwarded record type for inline media", async () => {
    render(<MessageItem message={{ ...base, type: "forward", submessages: [{ type: "video", content: "![New label](media://file_0000000000e008000000000004)" }] }} />);
    fireEvent.click(screen.getByRole("button", { name: /打开合并转发详情|Open forwarded messages/i }));
    expect(await screen.findByRole("button", { name: playVideo("New label") })).toBeTruthy();
  });

  it.each(["outer", "record"])("uses the %s media index for a forwarded inline reference", async (location) => {
    const url = "media://file_0000000000e008000000000004";
    const media = [{ url, type: "video" }];
    render(<MessageItem message={{ ...base, type: "forward", media: location === "outer" ? media : undefined, submessages: [{ type: "mixed", content: `![Arbitrary label](${url})`, media: location === "record" ? media : undefined }] }} />);
    fireEvent.click(screen.getByRole("button", { name: /打开合并转发详情|Open forwarded messages/i }));
    expect(await screen.findByRole("button", { name: playVideo("Arbitrary label") })).toBeTruthy();
    expect(screen.getAllByRole("button", { name: videoControl() })).toHaveLength(1);
  });

  it("shows a voice transcript from payload", () => {
    render(<MessageItem message={{ ...base, type: "voice", payload: { transcript: "你好，测试。" }, media: [{ url: "media://file_0000000000e008000000000004", type: "voice", name: "v.wav", durationMs: 3200 }] }} />);
    expect(screen.getByText("你好，测试。")).toBeTruthy();
  });

  it("shows a video as its cover with duration and size, and plays it in a dialog", async () => {
    const { container } = render(
      <MessageItem
        message={{
          ...base,
          type: "video",
          media: [
            { url: "media://file_0000000000e008000000000005", type: "video", name: "clip.mp4", durationMs: 90000, size: 2 * 1024 * 1024, thumbnail: "media://file_0000000000e008000000000006" },
            { url: "media://file_0000000000e008000000000006", type: "image", name: "封面" },
          ],
        }}
      />,
    );
    expect(screen.queryByRole("button", { name: imageControl() })).toBeNull();
    expect(container.querySelector("video")).toBeNull();
    expect(container.querySelector("img")!.getAttribute("src")).toBe("/files/file_0000000000e008000000000006");
    expect(screen.getByText("1:30")).toBeTruthy();
    expect(screen.getByText("2.0 MB")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: playVideo("clip.mp4", ["1:30", "2.0 MB"].join(messageText.separator)) }));
    const video = await waitFor(() => {
      const el = document.querySelector("video");
      expect(el).not.toBeNull();
      return el!;
    });
    expect(video.getAttribute("src")).toBe("/files/file_0000000000e008000000000005");
  });
});

describe("Go renderer fixtures", () => {
  it.each(rendererFixtures.filter((item) => item.type === "text" && item.payload?.quote && item.payload.quote.type !== "image"))("shows the quote once and retains the source: $name", async (fixture) => {
    const { container } = render(<MessageItem message={{ ...base, ...fixture }} />);
    const quote = fixture.payload!.quote!;
    if (fixture.sourceContent) expect(await screen.findByText(fixture.sourceContent.includes("[Pending]") ? "Reply" : fixture.sourceContent)).toBeTruthy();
    const quotes = container.querySelectorAll("blockquote");
    expect(quotes).toHaveLength(fixture.sourceContent.startsWith(">") ? 2 : 1);
    if (quote.content) {
      expect(screen.getAllByText(quote.content)).toHaveLength(1);
      expect(quotes[0].textContent).toContain(quote.content);
    } else {
      expect(screen.getAllByText("[语音]")).toHaveLength(1);
    }
    if (fixture.sourceContent.includes("[Pending]")) expect(quotes[1].textContent).toContain("[Pending]");
  });

  it("keeps a source block when neither attribution nor quote body identifies it", async () => {
    const fixture = rendererCase("quote before a source status block");
    const { container } = render(<MessageItem message={{ ...base, ...fixture, content: fixture.sourceContent, payload: { quote: { senderID: "contact_bob", type: "voice" } } }} />);
    expect(await screen.findByText("Reply")).toBeTruthy();
    expect(container.textContent).toContain("[Pending]");
    expect(container.querySelectorAll("blockquote")).toHaveLength(2);
    expect(screen.getAllByText("[语音]")).toHaveLength(1);
  });

  it.each(["video", "voice", "sticker"])("renders SDK %s media using its structured type", async (type) => {
    const fixture = rendererCase(`inline ${type} with a file ID`);
    const { container } = render(<MessageItem message={{ ...base, ...fixture, type: "mixed" }} />);
    const src = mediaURL(fixture).replace("media://", "/files/");
    if (type === "video") expect(await screen.findByRole("button", { name: playVideo("Video") })).toBeTruthy();
    if (type === "voice") await waitFor(() => expect(container.querySelector("audio")?.getAttribute("src")).toBe(src));
    if (type === "sticker") expect((await screen.findByRole("img", { name: "Sticker" })).getAttribute("src")).toBe(src);
    expect(container.querySelectorAll("audio, img, button[aria-label^='播放视频']")).toHaveLength(1);
    expect(screen.queryByText(/media:\/\//)).toBeNull();
  });
});

describe("content fallback", () => {
  it("renders quotes and line breaks when payload has no standard fields", async () => {
    const { container } = render(<MessageItem message={{ ...base, content: "> 某人 09-24 19:35\n> 123\n\n回复一下\n第二行" }} />);
    const quote = await waitFor(() => {
      const el = container.querySelector("blockquote");
      expect(el).not.toBeNull();
      return el!;
    });
    expect(quote.textContent).toContain("123");
    expect(screen.getByText(/回复一下/).querySelector("br")).not.toBeNull();
  });

  it("does not fetch third-party images from markdown", async () => {
    const { container } = render(<MessageItem message={{ ...base, content: "看 ![截图](https://cdn.example.com/a.png)" }} />);
    const link = await screen.findByRole("link", { name: "[截图]" });
    expect(link.getAttribute("href")).toBe("https://cdn.example.com/a.png");
    expect(container.querySelector("img")).toBeNull();
  });

  it("loads public HTTP(S) media items directly without a referrer", async () => {
    const { container } = render(<MessageItem message={{ ...base, type: "image", content: "", media: [{ url: "https://cdn.example.com/a.png?x=1", type: "image", name: "外链" }] }} />);
    await screen.findByRole("button", { name: viewImage("外链") });
    const img = container.querySelector("img")!;
    expect(img.getAttribute("src")).toBe("https://cdn.example.com/a.png?x=1");
    expect(img.getAttribute("referrerpolicy")).toBe("no-referrer");
  });

  it("uses the message's media item for an inline video, and leaves its cover to the video card", async () => {
    render(
      <MessageItem
        message={{
          ...base,
          type: "mixed",
          content: "看这个\n![视频 0:11](media://file_0000000000e008000000000007)\n![封面](media://file_0000000000e008000000000008)",
          media: [
            { url: "media://file_0000000000e008000000000007", type: "video", durationMs: 11000, size: 1024, thumbnail: "media://file_0000000000e008000000000008" },
            { url: "media://file_0000000000e008000000000008", type: "image", name: "封面" },
          ],
        }}
      />,
    );
    const play = await screen.findByRole("button", { name: playVideo("视频 0:11", ["0:11", "1.0 KB"].join(messageText.separator)) });
    expect(play.querySelector("img")!.getAttribute("src")).toBe("/files/file_0000000000e008000000000008");
    expect(screen.queryByRole("button", { name: imageControl() })).toBeNull();
  });

  it.each(["Video", "Voice", "Sticker", "arbitrary label", "视频 1:30", "语音", "动画表情"])("keeps untyped inline media neutral for label %s", async (label) => {
    const fixture = rendererCase("inline video with a file ID");
    const content = fixture.content.replace(/!\[[^\]]*\]/g, `![${label}]`);
    const { container } = render(<MessageItem message={{ ...base, type: "mixed", content }} />);
    const link = await screen.findByRole("link");
    expect(link.getAttribute("href")).toBe(mediaURL(fixture).replace("media://", "/files/"));
    expect(link.textContent).toContain(label);
    expect(container.querySelector("video, audio, img")).toBeNull();
    expect(screen.queryByRole("button", { name: new RegExp(`${videoControl().source}|${imageControl().source}`) })).toBeNull();
  });

  it.each(["Video", "Voice", "Sticker", "arbitrary label", "视频", "语音", "动画表情"])("uses structured inline media types with label %s", async (label) => {
    const fixture = rendererCase("mixed inline media with file IDs");
    const content = fixture.content.replace(/!\[[^\]]*\]/g, `![${label}]`);
    const { container } = render(<MessageItem message={{ ...base, ...fixture, content }} />);
    expect(await screen.findByRole("button", { name: playVideo(label) })).toBeTruthy();
    expect(container.querySelector("video")).toBeNull();
    expect(container.querySelector("audio")?.getAttribute("src")).toBe(mediaURL(fixture, 1).replace("media://", "/files/"));
    expect(screen.getByRole("img", { name: label }).getAttribute("src")).toBe(mediaURL(fixture, 2).replace("media://", "/files/"));
    expect(screen.queryByRole("button", { name: imageControl() })).toBeNull();
  });

  it.each(["video", "voice", "sticker"])("uses message type %s for a reference without media metadata", async (type) => {
    const fixture = rendererCase(`inline ${type} with a file ID`);
    const url = mediaURL(fixture);
    const content = fixture.content.replace(/!\[[^\]]*\]/g, "![arbitrary label]");
    const { container } = render(<MessageItem message={{ ...base, ...fixture, media: undefined, content }} />);
    if (type === "video") expect(await screen.findByRole("button", { name: playVideo("arbitrary label") })).toBeTruthy();
    if (type === "voice") await waitFor(() => expect(container.querySelector("audio")?.getAttribute("src")).toBe(url.replace("media://", "/files/")));
    if (type === "sticker") expect((await screen.findByRole("img", { name: "arbitrary label" })).getAttribute("src")).toBe(url.replace("media://", "/files/"));
    expect(screen.queryByRole("button", { name: imageControl() })).toBeNull();
  });

  it("keeps an unparsed link body as markdown text", async () => {
    render(<MessageItem message={{ ...base, type: "link", content: "[链接|标题](https://example.com/)" }} />);
    const link = await screen.findByRole("link", { name: "链接：标题" });
    expect(link.getAttribute("href")).toBe("https://example.com/");
  });

  it("keeps an unparsed location body as markdown text", async () => {
    render(<MessageItem message={{ ...base, type: "location", content: "[位置|某地|31.2|121.4]" }} />);
    expect(await screen.findByText("[位置|某地|31.2|121.4]")).toBeTruthy();
  });

  it("keeps an unparsed forwarded record body as markdown text", async () => {
    render(<MessageItem message={{ ...base, type: "forward", content: "[合并转发|记录]\n  甲 2026-09-24 18:35\n  欢迎" }} />);
    expect(await screen.findByText(/欢迎/)).toBeTruthy();
  });

  it("shows a label for content the source does not expand", () => {
    render(<MessageItem message={{ ...base, type: "contact", content: "[名片]" }} />);
    expect(screen.getByText("[名片]")).toBeTruthy();
  });

  it("keeps the name of a sticker given only as a third-party URL", () => {
    render(<MessageItem message={{ ...base, type: "sticker", content: "![动画表情](https://cdn.example.com/s.gif)" }} />);
    expect(screen.getByText("[动画表情]")).toBeTruthy();
    expect(screen.queryByRole("img")).toBeNull();
  });
});

describe("media retry", () => {
  it.each([
    [0, [750, 2250, 6000]],
    [0.5, [1000, 3000, 8000]],
    [0.999, [1249, 3748, 9996]],
  ] as const)("retries at bounded jitter %s, exhausts and resets the manual retry budget", (random, delays) => {
    vi.useFakeTimers();
    vi.spyOn(Math, "random").mockReturnValue(random);
    render(<MessageItem message={image()} />);
    const src = () => screen.getByRole("img", { name: "photo.png" }).getAttribute("src");
    expect(src()).toBe("/files/file_0000000000e008000000000000");

    delays.forEach((delay, i) => {
      fireEvent.error(screen.getByRole("img", { name: "photo.png" }));
      fireEvent.error(screen.getByRole("img", { name: "photo.png" }));
      act(() => vi.advanceTimersByTime(delay - 1));
      expect(src()).toBeNull();
      act(() => vi.advanceTimersByTime(1));
      expect(src()).toBe(`/files/file_0000000000e008000000000000?r=${i + 1}`);
    });

    fireEvent.error(screen.getByRole("img", { name: "photo.png" }));
    expect(screen.queryByRole("img", { name: "photo.png" })).toBeNull();
    expect(screen.getByText(formatMessage(messageText.loadMediaFailed, { name: "photo.png" }))).toBeTruthy();
    expect(screen.queryByRole("button", { name: viewImage("photo.png") })).toBeNull();
    act(() => vi.advanceTimersByTime(60_000));
    expect(screen.queryByRole("img", { name: "photo.png" })).toBeNull();

    fireEvent.click(screen.getByRole("button", { name: messageText.retry }));
    expect(src()).toBe("/files/file_0000000000e008000000000000?r=4");
    fireEvent.error(screen.getByRole("img", { name: "photo.png" }));
    act(() => vi.advanceTimersByTime(delays[0] - 1));
    expect(src()).toBeNull();
    act(() => vi.advanceTimersByTime(1));
    expect(src()).toBe("/files/file_0000000000e008000000000000?r=5");
    fireEvent.load(screen.getByRole("img", { name: "photo.png" }));
    expect(screen.getByRole<HTMLButtonElement>("button", { name: viewImage("photo.png") }).disabled).toBe(false);
    expect(screen.queryByRole("button", { name: messageText.retry })).toBeNull();
  });

  it("loads at most MEDIA_CONCURRENCY items per serving origin at a time", () => {
    const items = Array.from({ length: 6 }, (_, i) => ({ ...image(`media://file_0000000000e00800000000000${i}`), id: `m${i}`, media: [{ url: `media://file_0000000000e00800000000000${i}`, type: "image", name: `p${i}` }] }));
    const other = { ...image("https://cdn.example.test/other.png"), id: "o", channelID: "ch_2", media: [{ url: "https://cdn.example.test/other.png", type: "image", name: "other" }] };
    render(
      <>
        {items.map((m) => (
          <MessageItem key={m.id} message={m} />
        ))}
        <MessageItem message={other} />
      </>,
    );
    const requested = () => items.filter((_, i) => screen.getByRole("img", { name: `p${i}` }).hasAttribute("src")).length;
    expect(requested()).toBe(4);
    expect(screen.getByRole("img", { name: "other" }).hasAttribute("src")).toBe(true);

    act(() => void fireEvent.load(screen.getByRole("img", { name: "p0" })));
    expect(requested()).toBe(5);
    act(() => void fireEvent.error(screen.getByRole("img", { name: "p1" })));
    expect(screen.getByRole("img", { name: "p5" }).hasAttribute("src")).toBe(true);
  });

  it("shows an offline placeholder when the Channel answers 503", async () => {
    const fetchMock = vi.fn().mockResolvedValue(new Response(null, { status: 503 }));
    vi.stubGlobal("fetch", fetchMock);
    render(<MessageItem message={image()} />);
    fireEvent.error(screen.getByRole("img", { name: "photo.png" }));
    await waitFor(() => expect(screen.getByText(messageText.sourceOffline)).toBeTruthy());
    expect(fetchMock).toHaveBeenCalledWith("/files/file_0000000000e008000000000000", { method: "HEAD", cache: "no-store" });
    expect(screen.queryByRole("img", { name: "photo.png" })).toBeNull();
    vi.unstubAllGlobals();
  });

  it("keeps the backoff when the probe is not 503", async () => {
    vi.useFakeTimers();
    vi.spyOn(Math, "random").mockReturnValue(0.5);
    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(new Response(null, { status: 404 })));
    render(<MessageItem message={image()} />);
    fireEvent.error(screen.getByRole("img", { name: "photo.png" }));
    await act(async () => void (await vi.advanceTimersByTimeAsync(999)));
    expect(screen.getByRole("img", { name: "photo.png" }).hasAttribute("src")).toBe(false);
    await act(async () => void (await vi.advanceTimersByTimeAsync(1)));
    expect(screen.queryByText(messageText.sourceOffline)).toBeNull();
    expect(screen.getByRole("img", { name: "photo.png" }).getAttribute("src")).toBe("/files/file_0000000000e008000000000000?r=1");
    vi.unstubAllGlobals();
  });

  it("keeps a loaded image and stops retrying", () => {
    vi.useFakeTimers();
    render(<MessageItem message={image()} />);
    const img = screen.getByRole("img", { name: "photo.png" });
    fireEvent.load(img);
    act(() => vi.advanceTimersByTime(20_000));
    expect(img.getAttribute("src")).toBe("/files/file_0000000000e008000000000000");
  });
});
