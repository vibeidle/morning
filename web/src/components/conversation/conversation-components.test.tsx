import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Message } from "@/lib/api";
import { stopAllPlayback } from "@/lib/media-playback";
import { buildTimelineRows } from "@/lib/timeline";
import { chooseLocale } from "@/locales/locale-state";
import {
  AnnouncementCard,
  CallCard,
  CompactMedia,
  ContactCard,
  FloatingPills,
  ForwardCard,
  InlineKeyboard,
  LinkCard,
  LocationCard,
  MediaView,
  MessageRow,
  NoticeCard,
  PaymentCard,
  PinnedBar,
  PollCard,
  ReactionsBar,
  SelectionBar,
  Timeline,
  VoicePlayer,
} from "./index";

const IMG_URL_1 = "media://file_01jqrt5cy4e008000000000001/photo1.jpg";
const IMG_URL_2 = "media://file_01jqrt5cy4e008000000000002/photo2.jpg";
const VID_URL = "media://file_01jqrt5cy4e008000000000003/clip.mp4";
const AUD_URL_1 = "media://file_01jqrt5cy4e008000000000004/voice1.ogg";
const AUD_URL_2 = "media://file_01jqrt5cy4e008000000000005/voice2.ogg";

function msg(overrides: Partial<Message> = {}): Message {
  return {
    id: "m1",
    channelID: "ch_test",
    sessionID: "s_test",
    senderID: "u_alice",
    senderName: "Alice",
    type: "text",
    content: "Hello world",
    time: "2026-12-30T10:00:00Z",
    ...overrides,
  };
}

describe("Conversation v2 standardized components", () => {
  beforeEach(() => {
    chooseLocale("en");
  });

  afterEach(() => {
    cleanup();
    stopAllPlayback();
    vi.restoreAllMocks();
  });

  it("renders Douyin-style minimal image message without stray [图片] caption", () => {
    const m = msg({
      type: "image",
      content: "[图片]",
      media: [{ url: IMG_URL_1, type: "image", name: "photo1.jpg", width: 800, height: 600 }],
    });
    render(<MessageRow message={m} />);
    expect(screen.queryByText("[图片]")).toBeNull();
    expect(screen.getByRole("button", { name: /View full image/i })).toBeTruthy();
  });

  it("renders entities in UTF-16 mode without triggering inlineQuote and supports spoiler reveal", () => {
    const m = msg({
      content: "[a|b] secret",
      payload: {
        entities: [{ type: "spoiler", offset: 6, length: 6 }],
      },
    });
    render(<MessageRow message={m} />);
    expect(screen.getByText("[a|b]")).toBeTruthy();
    const spoilerBtn = screen.getByRole("button", { name: /Reveal spoiler/i });
    fireEvent.click(spoilerBtn);
    expect(screen.getByText("secret")).toBeTruthy();
    expect(screen.queryByRole("button", { name: /Reveal spoiler/i })).toBeNull();
  });

  it("renders clickable reply quote and invokes onJumpToQuote, and non-clickable deleted quote", () => {
    const onJump = vi.fn();
    const { rerender } = render(
      <MessageRow
        message={msg({
          content: "Got it",
          payload: {
            quote: { messageID: "m0", senderName: "Bob", content: "Original text" },
          },
        })}
        onJumpToQuote={onJump}
      />,
    );
    fireEvent.click(screen.getByRole("button", { name: /Jump to message/i }));
    expect(onJump).toHaveBeenCalledWith(expect.objectContaining({ messageID: "m0" }));

    rerender(
      <MessageRow
        message={msg({
          content: "Still here",
          payload: {
            quote: { messageID: "m0", deleted: true },
          },
        })}
        onJumpToQuote={onJump}
      />,
    );
    expect(screen.getByText("Original message deleted")).toBeTruthy();
    expect(screen.queryByRole("button", { name: /Jump to message/i })).toBeNull();
  });

  it("renders album video as static poster card without mounting <video> in stream", () => {
    const messages = [
      msg({
        id: "m1",
        type: "image",
        content: "[图片]",
        media: [{ url: IMG_URL_1, type: "image", name: "p1.jpg" }],
        payload: { meta: { albumID: "alb1" } },
      }),
      msg({
        id: "m2",
        type: "video",
        content: "[视频]",
        media: [{ url: VID_URL, type: "video", thumbnail: IMG_URL_2, durationMs: 65000, name: "clip.mp4" }],
        payload: { meta: { albumID: "alb1" } },
      }),
    ];
    const { rows } = buildTimelineRows(messages);
    const { container } = render(<Timeline rows={rows} />);
    expect(container.querySelector("video")).toBeNull();
    expect(screen.getByText("1:05")).toBeTruthy();
  });

  it("renders VoicePlayer without fake waveform when omitted, enforces exclusive playback, and treats AbortError as pause", async () => {
    const pauseSpy = vi.spyOn(HTMLMediaElement.prototype, "pause").mockImplementation(() => undefined);
    let callCount = 0;
    vi.spyOn(HTMLMediaElement.prototype, "play").mockImplementation(() => {
      callCount += 1;
      if (callCount === 1) return Promise.resolve();
      const abortErr = new Error("interrupted");
      abortErr.name = "AbortError";
      return Promise.reject(abortErr);
    });

    const { container } = render(
      <div>
        <VoicePlayer
          href="/files/voice1.ogg"
          media={{ url: AUD_URL_1, type: "voice", durationMs: 12000 }}
        />
        <VoicePlayer
          href="/files/voice2.ogg"
          media={{ url: AUD_URL_2, type: "voice", durationMs: 24000 }}
          hint={{ waveform: [20, 60, 100, 40] }}
          transcript="Hello voice"
        />
      </div>,
    );

    const playButtons = screen.getAllByRole("button", { name: /Play voice message/i });
    expect(playButtons).toHaveLength(2);
    expect(screen.getByText("Hello voice")).toBeTruthy();

    fireEvent.click(playButtons[0]);
    await waitFor(() => {
      expect(screen.getByRole("button", { name: /Pause voice message/i })).toBeTruthy();
    });

    fireEvent.click(playButtons[1]);
    await waitFor(() => {
      expect(pauseSpy).toHaveBeenCalled();
    });
    expect(container.textContent).not.toContain("Retry");
  });

  it("renders ForwardCard, opens ForwardDialog, navigates nested forward, and hides dialog when opening lightbox", async () => {
    const items = [
      {
        id: "f1",
        senderName: "Alice",
        type: "image",
        content: "Photo inside forward",
        media: [{ url: IMG_URL_1, type: "image", name: "nested.jpg" }],
      },
      {
        id: "f2",
        senderName: "Bob",
        type: "forward",
        content: "Inner forward",
        payload: { forward: { title: "Inner chat" } },
        submessages: [{ id: "f2_1", senderName: "Carol", type: "text", content: "Deep message" }],
      },
    ];
    render(<ForwardCard forward={{ title: "Release Sync", count: 2 }} items={items} />);
    fireEvent.click(screen.getByRole("button", { name: /Open forwarded messages/i }));
    const dialog = screen.getByRole("dialog");
    expect(within(dialog).getByText("Photo inside forward")).toBeTruthy();

    fireEvent.click(within(dialog).getByText("Inner chat"));
    expect(within(dialog).getByText("Deep message")).toBeTruthy();
    fireEvent.click(within(dialog).getByRole("button", { name: /Back/i }));
    expect(within(dialog).getByText("Photo inside forward")).toBeTruthy();

    const imgBtn = within(dialog).getByRole("button", { name: /View full image/i });
    const imgEl = imgBtn.querySelector("img");
    if (imgEl) fireEvent.load(imgEl);
    fireEvent.click(imgBtn);
    await waitFor(() => {
      expect(screen.getAllByRole("dialog")).toHaveLength(1);
    });
  });

  it("renders all rich card types accurately without fabricating unknown counts", () => {
    render(
      <div>
        <LinkCard link={{ kind: "video", url: "https://example.com/v", title: "Demo Video", durationMs: 120000, metrics: { likes: 12000 } }} />
        <LinkCard link={{ kind: "live", url: "https://example.com/l", title: "Live Stream", status: "live" }} />
        <LinkCard link={{ kind: "product", url: "https://example.com/p", title: "Widget", price: "$49", metrics: { sold: 500 } }} />
        <LinkCard link={{ kind: "music", url: "https://example.com/m", title: "Track One", author: { name: "Artist" } }} />
        <LinkCard link={{ kind: "app", url: "https://example.com/a", title: "Mini App" }} />
        <LocationCard location={{ latitude: 30.25, longitude: 120.15, name: "West Lake", address: "Hangzhou" }} />
        <ContactCard contact={{ contactID: "c1", name: "Dana", handle: "@dana", kind: "bot" }} />
        <PollCard poll={{ question: "Ship RC3?", options: [{ id: "1", text: "Yes", chosen: true }, { id: "2", text: "Wait" }] }} />
        <NoticeCard notice={{ appName: "CI", level: "error", title: "Build failed", fields: [{ label: "Latency", value: "412", unit: "ms" }] }} />
        <AnnouncementCard announcement={{ title: "Maint Notice", content: "Deploying tonight" }} />
        <CallCard call={{ kind: "video", status: "missed" }} />
        <PaymentCard payment={{ kind: "red_packet", amount: "88.00", currency: "CNY", note: "Congrats", status: "opened" }} />
        <ReactionsBar reactions={[{ emoji: "+1", count: 8, chosen: true }]} />
        <InlineKeyboard rows={[[{ text: "Docs", kind: "url", url: "https://example.com" }, { text: "Approve", kind: "callback" }]]} />
      </div>,
    );

    expect(screen.getByText("Demo Video")).toBeTruthy();
    expect(screen.getByText("LIVE")).toBeTruthy();
    expect(screen.getByText("$49")).toBeTruthy();
    expect(screen.getByText("Track One")).toBeTruthy();
    expect(screen.getByText("Mini App")).toBeTruthy();
    expect(screen.getByText("West Lake")).toBeTruthy();
    expect(screen.getByText("Dana")).toBeTruthy();
    expect(screen.getByText("Ship RC3?")).toBeTruthy();
    expect(screen.queryByText("0%")).toBeNull();
    expect(screen.getByText("Build failed")).toBeTruthy();
    expect(screen.getByText("Maint Notice")).toBeTruthy();
    expect(screen.getByText("Video call")).toBeTruthy();
    expect(screen.getByText("CNY 88.00")).toBeTruthy();
    expect((screen.getByRole("button", { name: "Approve" }) as HTMLButtonElement).disabled).toBe(true);
  });

  it("renders system events with localized template and unknown event.kind fallback to content", () => {
    const onJump = vi.fn();
    render(
      <div>
        <MessageRow
          message={msg({
            id: "s1",
            type: "system",
            content: "raw fallback",
            payload: {
              event: { kind: "message_pinned", actor: { name: "Alice" }, messageID: "m99" },
            },
          })}
          onJumpToMessage={onJump}
        />
        <MessageRow
          message={msg({
            id: "s2",
            type: "system",
            content: "Custom platform notice",
            payload: {
              event: { kind: "future_unknown_kind" },
            },
          })}
        />
      </div>,
    );

    fireEvent.click(screen.getByRole("button", { name: /Alice pinned a message/i }));
    expect(onJump).toHaveBeenCalledWith("m99");
    expect(screen.getByText("Custom platform notice")).toBeTruthy();
  });

  it("renders PinnedBar cycling, FloatingPills, and SelectionBar actions", () => {
    const onJumpPin = vi.fn();
    const onReturn = vi.fn();
    const onLatest = vi.fn();
    const onCopyText = vi.fn();
    const onCopyMd = vi.fn();
    const onCancel = vi.fn();

    render(
      <div>
        <PinnedBar
          pins={[
            { messageID: "p1", senderName: "Alice", content: "First pin" },
            { messageID: "p2", senderName: "Bob", content: "Second pin" },
          ]}
          onJumpToPinned={onJumpPin}
        />
        <FloatingPills
          canReturn
          showBackToLatest
          unreadCount={3}
          onReturn={onReturn}
          onBackToLatest={onLatest}
        />
        <SelectionBar
          count={2}
          onCopyText={onCopyText}
          onCopyMarkdown={onCopyMd}
          onCancel={onCancel}
        />
      </div>,
    );

    fireEvent.click(screen.getByRole("button", { name: /Next pinned/i }));
    expect(onJumpPin).toHaveBeenCalledWith(expect.objectContaining({ messageID: "p2" }));

    fireEvent.click(screen.getByRole("button", { name: /Back to previous spot/i }));
    expect(onReturn).toHaveBeenCalledTimes(1);

    fireEvent.click(screen.getByRole("button", { name: /3 new messages/i }));
    expect(onLatest).toHaveBeenCalledTimes(1);

    fireEvent.click(screen.getByRole("button", { name: /Copy Markdown/i }));
    expect(onCopyMd).toHaveBeenCalledTimes(1);
    fireEvent.click(screen.getByRole("button", { name: /Copy text/i }));
    expect(onCopyText).toHaveBeenCalledTimes(1);
  });

  it("handles recalled album break, partial poll votes without 100%, mixed entities:[] attachments, and other+quote", () => {
    const recalledAlbum = buildTimelineRows([
      msg({ id: "a1", type: "image", media: [{ url: IMG_URL_1, type: "image" }], payload: { meta: { albumID: "g1" } } }),
      msg({ id: "a2", type: "image", media: [{ url: IMG_URL_2, type: "image" }], payload: { meta: { albumID: "g1", recalled: true } } }),
    ]);
    expect(recalledAlbum.rows).toHaveLength(2);
    expect(recalledAlbum.rows[1].kind).toBe("notice");

    render(
      <div>
        <PollCard
          poll={{
            question: "Partial votes",
            options: [
              { id: "o1", text: "Option A", votes: 2 },
              { id: "o2", text: "Option B" },
            ],
          }}
        />
        <MessageRow
          message={msg({
            id: "m_mixed_ent",
            type: "mixed",
            content: `![actual](${IMG_URL_1})`,
            media: [{ url: IMG_URL_1, type: "image", name: "actual.jpg" }],
            payload: { entities: [] },
          })}
        />
        <MessageRow
          message={msg({
            id: "m_other_quote",
            type: "other",
            content: "",
            payload: {
              quote: { messageID: "m0", senderName: "Bob", content: "Quoted line" },
              poll: { question: "After quote?", options: [{ id: "1", text: "Yes" }] },
            },
          })}
        />
      </div>,
    );

    expect(screen.queryByText("100%")).toBeNull();
    expect(screen.getByRole("button", { name: /View full image: actual\.jpg/i })).toBeTruthy();
    expect(screen.getByText("Quoted line")).toBeTruthy();
    expect(screen.getByText("After quote?")).toBeTruthy();
  });

  it("hides original text when meta.recalled is set, keeps type=recall text, and shows neutral live badge without status", () => {
    render(
      <div>
        <MessageRow
          message={msg({
            id: "m_recalled_text",
            type: "text",
            senderName: "Alice",
            content: "Secret original text",
            payload: { meta: { recalled: true } },
          })}
        />
        <MessageRow
          message={msg({
            id: "m_recall_type",
            type: "recall",
            senderName: "Bob",
            content: "Bob recalled a message (custom)",
          })}
        />
        <LinkCard link={{ kind: "live", url: "https://example.com/live", title: "Archived Stream" }} />
      </div>,
    );

    expect(screen.queryByText("Secret original text")).toBeNull();
    expect(screen.getByText("Alice recalled a message")).toBeTruthy();
    expect(screen.getByText("Bob recalled a message (custom)")).toBeTruthy();
    expect(screen.queryByText("LIVE")).toBeNull();
    expect(screen.getByText("Live")).toBeTruthy();
  });

  it("uses pure CSS hover visibility for MessageRow toolbar, portrait video card ratio, and blurred lightbox spoiler thumbs", () => {
    const { container } = render(
      <div>
        <MessageRow
          message={msg({ id: "m_css_1", content: "Row one" })}
          onReply={() => undefined}
        />
        <MessageRow
          message={msg({ id: "m_css_2", content: "Row two" })}
          onReply={() => undefined}
        />
        <LinkCard
          link={{
            kind: "video",
            url: "https://example.com/v-portrait",
            title: "Portrait clip",
            thumbnail: IMG_URL_1,
            aspectRatio: 9 / 16,
          }}
        />
        <VoicePlayer
          href="/files/file_01jqrt5cy4e008000000000004/voice1.ogg"
          media={{ url: AUD_URL_1, type: "voice", durationMs: 5000 }}
          hint={{ waveform: [10, 80, 40, 90, 20, 60] }}
        />
        <MessageRow
          message={msg({
            id: "m_album_spoiler",
            type: "image",
            content: "",
            media: [
              { url: IMG_URL_1, type: "image", name: "hidden.jpg" },
              { url: IMG_URL_2, type: "image", name: "open.jpg" },
            ],
            payload: { mediaHints: [{ spoiler: true }, {}] },
          })}
        />
      </div>,
    );

    const toolbars = container.querySelectorAll("[data-message-toolbar]");
    expect(toolbars).toHaveLength(2);
    for (const bar of toolbars) {
      expect(bar.className).toContain("opacity-0");
      expect(bar.className).toContain("pointer-events-none");
      expect(bar.className).toContain("group-hover/row:opacity-100");
      expect(bar.className).not.toContain("-top-2.5");
    }

    const portraitThumb = container.querySelector(".w-\\[68px\\]");
    expect(portraitThumb).not.toBeNull();

    const slider = screen.getByRole("slider");
    expect(slider.querySelectorAll("span").length).toBeGreaterThanOrEqual(24);

    const openImgBtn = screen.getByRole("button", { name: /View full image: open\.jpg/i });
    const openImg = openImgBtn.querySelector("img");
    if (openImg) fireEvent.load(openImg);
    fireEvent.click(openImgBtn);

    const dialog = screen.getByRole("dialog");
    const thumbs = dialog.querySelectorAll("button[aria-label*='1 / 2'] img, button[aria-label*='2 / 2'] img");
    expect(thumbs[0]?.className).toContain("blur-md");
    expect(thumbs[1]?.className).not.toContain("blur-md");
  });

  it("aligns typography to 13px (text-sm), renders first-day date-only divider with HH:MM clock times, and reserves placeholder height for unsized loading images", () => {
    const items = [
      msg({ id: "m_t1", content: "First message", time: "2026-12-27T04:04:00Z" }),
      msg({
        id: "m_t2",
        type: "image",
        content: "",
        time: "2026-12-28T05:39:00Z",
        media: [{ url: IMG_URL_1, type: "image", name: "unsized.jpg" }],
      }),
    ];
    const built = buildTimelineRows(items);
    expect(built.rows[0].showDayDivider).toBe(true);
    expect(built.rows[1].showDayDivider).toBe(true);

    const { container } = render(<Timeline rows={built.rows} />);
    const separators = screen.getAllByRole("separator");
    expect(separators).toHaveLength(2);
    for (const sep of separators) {
      expect(sep.textContent).not.toMatch(/\d{2}:\d{2}/);
    }

    const times = Array.from(container.querySelectorAll("time")).map((el) => el.textContent ?? "");
    expect(times.every((t) => /^\d{2}:\d{2}$/.test(t))).toBe(true);

    const bodyEl = screen.getByText("First message").closest("[data-locale-data]");
    expect(bodyEl?.className).toContain("text-sm");
    expect(bodyEl?.className).not.toContain("text-base");

    const loadingBox = container.querySelector(".h-\\[160px\\].w-\\[220px\\]");
    expect(loadingBox).not.toBeNull();
  });

  it("shrink-wraps single unsized images to their fitted natural dimensions without stretching to 380px or upscaling", () => {
    render(
      <MessageRow
        message={msg({
          id: "m_unsized_small",
          type: "image",
          content: "",
          media: [{ url: IMG_URL_1, type: "image", name: "thumb.webp" }],
        })}
      />,
    );

    const btn = screen.getByRole("button", { name: /View full image: thumb\.webp/i });
    const card = btn.parentElement as HTMLElement;
    expect(card.className).toContain("h-[160px]");
    expect(card.className).toContain("w-[220px]");

    const img = btn.querySelector("img") as HTMLImageElement;
    expect(img).not.toBeNull();
    Object.defineProperty(img, "naturalWidth", { value: 63, configurable: true });
    Object.defineProperty(img, "naturalHeight", { value: 160, configurable: true });
    fireEvent.load(img);

    expect(card.classList.contains("box-content")).toBe(true);
    expect(card.classList.contains("w-fit")).toBe(false);
    expect(card.className).not.toContain("h-[160px]");
    expect(card.style.width).toBe("min(63px, 100% - 2px)");
    expect(card.style.aspectRatio).toBe("63 / 160");
    expect(card.style.maxHeight).toBe("300px");
    expect(card.style.minWidth).toBe("1px");
    expect(card.style.minHeight).toBe("1px");
    expect(btn.style.width).toBe("");
    expect(btn.classList.contains("size-full")).toBe(true);
    expect(img.className).toContain("size-full");
    expect(img.className).toContain("object-contain");
  });

  it("computes fitted display width for large unsized portrait images after load", () => {
    render(
      <MessageRow
        message={msg({
          id: "m_unsized_portrait",
          type: "image",
          content: "",
          media: [{ url: IMG_URL_1, type: "image", name: "screenshot.png" }],
        })}
      />,
    );

    const btn = screen.getByRole("button", { name: /View full image: screenshot\.png/i });
    const card = btn.parentElement as HTMLElement;
    const img = btn.querySelector("img") as HTMLImageElement;
    Object.defineProperty(img, "naturalWidth", { value: 1440, configurable: true });
    Object.defineProperty(img, "naturalHeight", { value: 3122, configurable: true });
    fireEvent.load(img);

    expect(card.classList.contains("box-content")).toBe(true);
    expect(card.style.width).toBe("min(138px, 100% - 2px)");
    expect(card.style.aspectRatio).toBe("1440 / 3122");
    expect(card.style.maxHeight).toBe("300px");
    expect(btn.style.width).toBe("");
    expect(btn.classList.contains("size-full")).toBe(true);
  });

  it("keeps w-fit on single unsized image container when naturalWidth is unavailable", () => {
    render(
      <MessageRow
        message={msg({
          id: "m_unsized_zero",
          type: "image",
          content: "",
          media: [{ url: IMG_URL_1, type: "image", name: "zero-dim.jpg" }],
        })}
      />,
    );

    const btn = screen.getByRole("button", { name: /View full image: zero-dim\.jpg/i });
    const card = btn.parentElement as HTMLElement;
    const img = btn.querySelector("img") as HTMLImageElement;
    fireEvent.load(img);

    expect(card.className).toContain("w-fit");
    expect(card.style.width).toBe("");
    expect(card.style.aspectRatio).toBe("");
    expect(btn.style.width).toBe("");
    expect(btn.style.aspectRatio).toBe("");
  });

  it("fits single sized square image to 300px width instead of stretching to 380px", () => {
    render(
      <MessageRow
        message={msg({
          id: "m_sized_square",
          type: "image",
          content: "",
          media: [{ url: IMG_URL_1, type: "image", name: "square.png", width: 1024, height: 1024 }],
        })}
      />,
    );

    const btn = screen.getByRole("button", { name: /View full image: square\.png/i });
    const card = btn.parentElement as HTMLElement;
    const cellWrapper = card.parentElement as HTMLElement;
    const albumWrapper = cellWrapper.parentElement as HTMLElement;
    expect(albumWrapper.classList.contains("block")).toBe(true);
    expect(albumWrapper.classList.contains("min-w-0")).toBe(true);
    expect(cellWrapper.classList.contains("min-w-0")).toBe(true);
    expect(card.classList.contains("box-content")).toBe(true);
    expect(card.classList.contains("w-fit")).toBe(false);
    expect(card.style.width).toBe("min(300px, 100% - 2px)");
    expect(card.style.aspectRatio).toBe("1024 / 1024");
    expect(card.style.maxHeight).toBe("300px");
    expect(btn.style.width).toBe("");
    expect(btn.classList.contains("size-full")).toBe(true);
  });

  it("shrink-wraps single portrait animation image without stretching wide", () => {
    render(
      <MessageRow
        message={msg({
          id: "m_anim_portrait",
          type: "image",
          content: "",
          media: [{ url: IMG_URL_1, type: "image", name: "portrait.gif" }],
          payload: { mediaHints: [{ presentation: "animation" }] },
        })}
      />,
    );

    const btn = screen.getByRole("button", { name: /View full image: portrait\.gif/i });
    const card = btn.parentElement as HTMLElement;
    const img = btn.querySelector("img") as HTMLImageElement;
    expect(card.className).toContain("w-fit");
    expect(img.classList.contains("w-auto")).toBe(true);
    expect(img.classList.contains("w-full")).toBe(false);
    expect(img.classList.contains("max-w-full")).toBe(true);

    Object.defineProperty(img, "naturalWidth", { value: 120, configurable: true });
    Object.defineProperty(img, "naturalHeight", { value: 240, configurable: true });
    fireEvent.load(img);

    expect(card.classList.contains("box-content")).toBe(true);
    expect(card.classList.contains("w-fit")).toBe(false);
    expect(card.style.width).toBe("min(120px, 100% - 2px)");
    expect(card.style.aspectRatio).toBe("120 / 240");
    expect(card.style.maxHeight).toBe("260px");
    expect(btn.style.width).toBe("");
    expect(btn.classList.contains("size-full")).toBe(true);
  });

  it("renders failed and offline 63x160 animation fallbacks unclipped with accessible retry and download controls", async () => {
    vi.useFakeTimers();
    try {
      vi.spyOn(globalThis, "fetch").mockResolvedValue(new Response(null, { status: 404 }));

      const { unmount } = render(
        <MessageRow
          message={msg({
            id: "m_anim_failed",
            type: "image",
            content: "",
            media: [{ url: IMG_URL_1, type: "image", name: "broken.gif", width: 63, height: 160 }],
            payload: { mediaHints: [{ presentation: "animation" }] },
          })}
        />,
      );

      for (let attempt = 0; attempt < 4; attempt += 1) {
        const img = screen.getByRole("img", { name: "broken.gif" });
        fireEvent.error(img);
        await act(async () => {
          await vi.advanceTimersByTimeAsync(15000);
        });
      }

      const retryBtn = screen.getByRole("button", { name: /Retry/i });
      const downloadLink = screen.getByRole("link", { name: /Download broken\.gif/i });
      const fallbackCard = retryBtn.parentElement as HTMLElement;
      expect(downloadLink).toBeTruthy();
      expect(fallbackCard.style.width).toBe("");
      expect(fallbackCard.style.aspectRatio).toBe("");
      expect(fallbackCard.parentElement?.style.width ?? "").toBe("");
      expect(fallbackCard.parentElement?.className ?? "").not.toContain("overflow-hidden");

      unmount();

      vi.spyOn(globalThis, "fetch").mockResolvedValue(new Response(null, { status: 503 }));
      render(
        <MessageRow
          message={msg({
            id: "m_anim_offline",
            type: "image",
            content: "",
            media: [{ url: IMG_URL_2, type: "image", name: "offline.gif", width: 63, height: 160 }],
            payload: { mediaHints: [{ presentation: "animation" }] },
          })}
        />,
      );

      const offlineImg = screen.getByRole("img", { name: "offline.gif" });
      fireEvent.error(offlineImg);
      await act(async () => {
        await Promise.resolve();
        await Promise.resolve();
      });

      const offlineRetry = screen.getByRole("button", { name: /Retry/i });
      const offlineCard = offlineRetry.parentElement as HTMLElement;
      expect(offlineCard.style.width).toBe("");
      expect(offlineCard.parentElement?.style.width ?? "").toBe("");
      expect(offlineCard.parentElement?.className ?? "").not.toContain("overflow-hidden");
    } finally {
      vi.useRealTimers();
    }
  });

  it("keeps extreme aspect ratio unsized images (380x1 and 1x380) positive inside the outer border", () => {
    render(
      <div>
        <MessageRow
          message={msg({
            id: "m_extreme_wide",
            type: "image",
            content: "",
            media: [{ url: IMG_URL_1, type: "image", name: "wide-line.png" }],
          })}
        />
        <MessageRow
          message={msg({
            id: "m_extreme_tall",
            type: "image",
            content: "",
            media: [{ url: IMG_URL_2, type: "image", name: "tall-line.png" }],
          })}
        />
      </div>,
    );

    const wideBtn = screen.getByRole("button", { name: /View full image: wide-line\.png/i });
    const wideCard = wideBtn.parentElement as HTMLElement;
    const wideImg = wideBtn.querySelector("img") as HTMLImageElement;
    Object.defineProperty(wideImg, "naturalWidth", { value: 380, configurable: true });
    Object.defineProperty(wideImg, "naturalHeight", { value: 1, configurable: true });
    fireEvent.load(wideImg);

    expect(wideCard.classList.contains("box-content")).toBe(true);
    expect(wideCard.classList.contains("w-fit")).toBe(false);
    expect(wideCard.style.width).toBe("min(380px, 100% - 2px)");
    expect(wideCard.style.aspectRatio).toBe("380 / 1");
    expect(wideCard.style.minWidth).toBe("1px");
    expect(wideCard.style.minHeight).toBe("1px");
    expect(wideBtn.style.width).toBe("");
    expect(wideBtn.classList.contains("size-full")).toBe(true);

    const tallBtn = screen.getByRole("button", { name: /View full image: tall-line\.png/i });
    const tallCard = tallBtn.parentElement as HTMLElement;
    const tallImg = tallBtn.querySelector("img") as HTMLImageElement;
    Object.defineProperty(tallImg, "naturalWidth", { value: 1, configurable: true });
    Object.defineProperty(tallImg, "naturalHeight", { value: 380, configurable: true });
    fireEvent.load(tallImg);

    expect(tallCard.classList.contains("box-content")).toBe(true);
    expect(tallCard.classList.contains("w-fit")).toBe(false);
    expect(tallCard.style.width).toBe("min(1px, 100% - 2px)");
    expect(tallCard.style.aspectRatio).toBe("1 / 380");
    expect(tallCard.style.maxHeight).toBe("300px");
    expect(tallCard.style.minWidth).toBe("1px");
    expect(tallCard.style.minHeight).toBe("1px");
    expect(tallBtn.style.width).toBe("");
    expect(tallBtn.classList.contains("size-full")).toBe(true);
  });

  it("preserves baseline compact rendering for quoted single images and animations", () => {
    render(
      <CompactMedia.Provider value>
        <MediaView media={{ url: IMG_URL_1, type: "image", name: "quoted-unsized.webp" }} />
        <MediaView
          media={{ url: IMG_URL_2, type: "image", name: "quoted-anim.gif", width: 63, height: 160 }}
          hint={{ presentation: "animation" }}
        />
      </CompactMedia.Provider>,
    );

    const imgBtn = screen.getByRole("button", { name: /View full image: quoted-unsized\.webp/i });
    const imgCard = imgBtn.parentElement as HTMLElement;
    const imgEl = imgBtn.querySelector("img") as HTMLImageElement;
    Object.defineProperty(imgEl, "naturalWidth", { value: 63, configurable: true });
    Object.defineProperty(imgEl, "naturalHeight", { value: 160, configurable: true });
    fireEvent.load(imgEl);

    expect(imgCard.className).toContain("h-16");
    expect(imgCard.className).toContain("w-24");
    expect(imgCard.className).not.toContain("w-fit");
    expect(imgCard.style.width).toBe("");
    expect(imgBtn.style.width).toBe("");
    expect(imgBtn.className).toContain("size-full");
    expect(imgEl.className).toContain("w-auto");
    expect(imgEl.className).toContain("object-contain");

    const animBtn = screen.getByRole("button", { name: /View full image: quoted-anim\.gif/i });
    const animCard = animBtn.parentElement as HTMLElement;
    const animImg = animBtn.querySelector("img") as HTMLImageElement;
    expect(animCard.className).toContain("max-w-[280px]");
    expect(animCard.className).not.toContain("w-fit");
    expect(animCard.style.width).toBe("");
    expect(animBtn.style.width).toBe("");
    expect(animBtn.className).toContain("size-full");
    expect(animImg.className).toContain("w-full");
    expect(animImg.className).toContain("max-h-[260px]");
  });
});
