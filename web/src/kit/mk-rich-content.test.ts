// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import "./index";
import { avatarHueOf, avatarInitials } from "./elements/mk-avatar";

const VALID_FILE = "file_0000000000e008000000000000";
const VALID_MEDIA_MP4 = `media://${VALID_FILE}.mp4`;
const VALID_MEDIA_POSTER = "media://file_0000000000e008000000000001.jpg";
const VALID_MEDIA_DOC = `media://${VALID_FILE}/quarterly-report.pdf`;

class MockIntersectionObserver implements IntersectionObserver {
  static instances: MockIntersectionObserver[] = [];
  readonly root: Element | Document | null = null;
  readonly rootMargin: string;
  readonly scrollMargin = "0px";
  readonly thresholds: readonly number[] = [0];
  readonly observed = new Set<Element>();
  readonly #cb: IntersectionObserverCallback;

  constructor(callback: IntersectionObserverCallback, options?: IntersectionObserverInit) {
    this.#cb = callback;
    this.rootMargin = options?.rootMargin ?? "0px";
    MockIntersectionObserver.instances.push(this);
  }

  observe(target: Element): void {
    this.observed.add(target);
  }

  unobserve(target: Element): void {
    this.observed.delete(target);
  }

  disconnect(): void {
    this.observed.clear();
  }

  takeRecords(): IntersectionObserverEntry[] {
    return [];
  }

  trigger(target: Element, isIntersecting = true): void {
    this.#cb([{ target, isIntersecting } as IntersectionObserverEntry], this);
  }
}

function patchDialogProto(): () => void {
  const origShowModal = HTMLDialogElement.prototype.showModal;
  const origClose = HTMLDialogElement.prototype.close;
  const origMatches = HTMLDialogElement.prototype.matches;
  const modalSet = new WeakSet<HTMLDialogElement>();

  HTMLDialogElement.prototype.showModal = function showModal(this: HTMLDialogElement) {
    modalSet.add(this);
    this.setAttribute("open", "");
  };
  HTMLDialogElement.prototype.close = function close(this: HTMLDialogElement, returnValue?: string) {
    if (returnValue !== undefined) this.returnValue = returnValue;
    modalSet.delete(this);
    this.removeAttribute("open");
    this.dispatchEvent(new Event("close"));
  };
  HTMLDialogElement.prototype.matches = (function matches(this: HTMLDialogElement, selector: string): boolean {
    if (selector === ":modal") return modalSet.has(this);
    return origMatches.call(this, selector);
  }) as Element["matches"];

  return () => {
    HTMLDialogElement.prototype.showModal = origShowModal;
    HTMLDialogElement.prototype.close = origClose;
    HTMLDialogElement.prototype.matches = origMatches;
  };
}

function installBridge(overrides?: {
  saveReject?: boolean;
}) {
  const openExternal = vi.fn(async (_url: string) => {});
  const filesSave = vi.fn(async (_options: MorningFileSaveOptions) => {
    if (overrides?.saveReject) throw new Error("save failed");
  });
  const toast = vi.fn(async () => {});
  const filesUrl = vi.fn((ref: string) => {
    if (ref.startsWith("media://file_")) return `https://morning.local/files/${ref.slice(8)}`;
    if (ref.startsWith("file_")) return `https://morning.local/files/${ref}`;
    throw new Error("Invalid file reference.");
  });
  Object.defineProperty(window, "morning", {
    configurable: true,
    value: {
      openExternal,
      files: { url: filesUrl, save: filesSave },
      ui: { toast },
      context: { slot: "page", locale: "en", contextRevision: 1 },
      onContext: (fn: (ctx: MorningViewContext) => void) => {
        fn({ slot: "page", locale: "en", contextRevision: 1 });
        return () => {};
      },
      onVisibility: () => () => {},
      visibility: "visible",
    },
  });
  return { openExternal, filesSave, filesUrl, toast };
}

afterEach(() => {
  document.body.replaceChildren();
  delete (window as { morning?: unknown }).morning;
  delete (globalThis as { IntersectionObserver?: unknown }).IntersectionObserver;
  MockIntersectionObserver.instances = [];
  vi.useRealTimers();
  vi.restoreAllMocks();
});

describe("<mk-markdown>", () => {
  it("supports doc vs im mode, [type|title] prefix formatting, remote image downgrade, and mediaItems poster dedup", () => {
    installBridge();

    const docEl = document.createElement("mk-markdown") as MkMarkdownElement;
    docEl.content = "line1\nline2\n\n![chart](https://cdn.example.com/chart.png)\n\n- [x] done";
    document.body.append(docEl);

    expect(docEl.mode).toBe("doc");
    expect(docEl.querySelector("br")).toBeNull();
    const img = docEl.querySelector("img");
    expect(img?.getAttribute("src")).toBe("https://cdn.example.com/chart.png");
    expect(img?.getAttribute("referrerpolicy")).toBe("no-referrer");
    const checkbox = docEl.querySelector('input[type="checkbox"]') as HTMLInputElement | null;
    expect(checkbox?.disabled).toBe(true);
    expect(checkbox?.checked).toBe(true);

    const imEl = document.createElement("mk-markdown") as MkMarkdownElement;
    imEl.mode = "im";
    imEl.mediaItems = [
      { url: VALID_MEDIA_MP4, type: "video", thumbnail: VALID_MEDIA_POSTER, durationMs: 65_000, size: 2048 },
    ];
    imEl.content = [
      "a\nb",
      "[Article|Morning Release](https://example.com/rel)",
      "[TooLongPrefix|KeepRaw](https://example.com/raw)",
      "![remote](https://cdn.example.com/photo.png)",
      `![cover](${VALID_MEDIA_POSTER})`,
      `![clip](${VALID_MEDIA_MP4})`,
    ].join("\n\n");
    document.body.append(imEl);

    expect(imEl.querySelector("br")).not.toBeNull();
    expect(imEl.querySelector("img")).toBeNull();
    const links = [...imEl.querySelectorAll("a")].map((a) => a.textContent);
    expect(links).toEqual(["Article：Morning Release", "TooLongPrefix|KeepRaw", "[remote]"]);
    const medias = [...imEl.querySelectorAll("mk-media")] as MkMediaElement[];
    expect(medias).toHaveLength(1);
    expect(medias[0].src).toBe(VALID_MEDIA_MP4);
    expect(medias[0].durationMs).toBe(65_000);
    expect(imEl.querySelector("p mk-media")).toBeNull();
  });

  it("ignores Light DOM child fallback and dispatches cancelable mk-link-click with synchronous bridge calls", async () => {
    const bridge = installBridge({ saveReject: true });

    const el = document.createElement("mk-markdown") as MkMarkdownElement;
    el.append(document.createTextNode("ignored fallback child"));
    document.body.append(el);
    expect(el.textContent).toBe("");

    el.content = `[Ext](https://example.com/a) [Doc](${VALID_MEDIA_DOC})`;
    const [extLink, mediaLink] = [...el.querySelectorAll("a")];
    expect(extLink).toBeDefined();
    expect(mediaLink).toBeDefined();

    const events: MkLinkClickDetail[] = [];
    el.addEventListener("mk-link-click", (e) => {
      events.push((e as CustomEvent<MkLinkClickDetail>).detail);
      if ((e as CustomEvent<MkLinkClickDetail>).detail.href === "https://example.com/a") {
        e.preventDefault();
      }
    });

    extLink.click();
    expect(events).toEqual([{ href: "https://example.com/a", text: "Ext", kind: "external" }]);
    expect(bridge.openExternal).not.toHaveBeenCalled();

    const el2 = document.createElement("mk-markdown") as MkMarkdownElement;
    el2.content = `[Go](https://example.com/go) [Report](${VALID_MEDIA_DOC})`;
    document.body.append(el2);
    const [goLink, reportLink] = [...el2.querySelectorAll("a")];

    goLink.click();
    expect(bridge.openExternal).toHaveBeenCalledTimes(1);
    expect(bridge.openExternal).toHaveBeenCalledWith("https://example.com/go");

    reportLink.click();
    expect(bridge.filesSave).toHaveBeenCalledTimes(1);
    expect(bridge.filesSave).toHaveBeenCalledWith({ ref: VALID_MEDIA_DOC, name: "Report" });
    expect("channelID" in bridge.filesSave.mock.calls[0][0]).toBe(false);

    await Promise.resolve();
    await Promise.resolve();
    expect(bridge.toast).toHaveBeenCalledWith({ kind: "error", message: "Could not save file" });
  });
});

describe("<mk-media> and singleton lightbox", () => {
  it("infers kind strictly from kind/mimeType/URL extension (never display name) and respects attribute priority", () => {
    const el = document.createElement("mk-media") as MkMediaElement;
    el.media = {
      url: "https://cdn.example.com/opaque-blob",
      name: "looks-like-photo.png",
      size: 2048,
    };
    document.body.append(el);
    expect(el.shadowRoot?.querySelector('[part="file-card"]')).not.toBeNull();
    expect(el.shadowRoot?.querySelector("img")).toBeNull();

    el.name = "Explicit Name.pdf";
    expect(el.shadowRoot?.querySelector(".file-name")?.textContent).toBe("Explicit Name.pdf");
    el.mimeType = "image/png";
    expect(el.shadowRoot?.querySelector('[part="image"]')).not.toBeNull();
  });

  it("defers load via 400px IntersectionObserver, retries 3 times with backoff, emits status:'failed' without HEAD fetch, and supports manual retry", () => {
    vi.useFakeTimers();
    const fetchSpy = vi.spyOn(globalThis, "fetch");
    (globalThis as { IntersectionObserver?: typeof IntersectionObserver }).IntersectionObserver = MockIntersectionObserver;

    const el = document.createElement("mk-media") as MkMediaElement;
    el.src = "https://cdn.example.com/pic.png";
    el.kind = "image";
    document.body.append(el);

    const imgBeforeVisible = el.shadowRoot?.querySelector('img[part="image"]') as HTMLImageElement | null;
    expect(imgBeforeVisible).not.toBeNull();
    expect(imgBeforeVisible?.getAttribute("src")).toBeNull();

    const observer = MockIntersectionObserver.instances.find((o) => o.rootMargin === "400px");
    expect(observer).toBeDefined();
    observer?.trigger(el, true);

    const errors: MkMediaErrorDetail[] = [];
    el.addEventListener("mk-error", (e) => errors.push((e as CustomEvent<MkMediaErrorDetail>).detail));

    for (let attempt = 0; attempt < 3; attempt += 1) {
      const img = el.shadowRoot?.querySelector('img[part="image"]') as HTMLImageElement | null;
      expect(img?.getAttribute("src")).toBeTruthy();
      img?.dispatchEvent(new Event("error"));
      vi.advanceTimersByTime(15_000);
    }

    const finalImg = el.shadowRoot?.querySelector('img[part="image"]') as HTMLImageElement | null;
    expect(finalImg?.getAttribute("src")).toContain("r=3");
    finalImg?.dispatchEvent(new Event("error"));

    expect(errors).toEqual([{ src: "https://cdn.example.com/pic.png", kind: "image", status: "failed" }]);
    expect(fetchSpy).not.toHaveBeenCalled();

    const retryBtn = el.shadowRoot?.querySelector('[part="retry-btn"]') as HTMLButtonElement | null;
    expect(retryBtn).not.toBeNull();
    retryBtn?.click();

    const retriedImg = el.shadowRoot?.querySelector('img[part="image"]') as HTMLImageElement | null;
    expect(retriedImg?.getAttribute("src")).toContain("r=4");

    const loads: MkMediaLoadDetail[] = [];
    el.addEventListener("mk-load", (e) => loads.push((e as CustomEvent<MkMediaLoadDetail>).detail));
    retriedImg?.dispatchEvent(new Event("load"));
    expect(loads).toEqual([{ src: "https://cdn.example.com/pic.png", kind: "image" }]);
    expect(el.shadowRoot?.querySelector('img[part="image"]')).toBe(retriedImg);
  });

  it("opens and closes the singleton Shadow <dialog> lightbox with focus restoration and dispatches cancelable mk-save", () => {
    const restoreDialog = patchDialogProto();
    const bridge = installBridge();
    try {
      const media = document.createElement("mk-media") as MkMediaElement;
      media.src = "https://cdn.example.com/full.png";
      media.name = "Diagram";
      document.body.append(media);

      const img = media.shadowRoot?.querySelector('img[part="image"]') as HTMLImageElement;
      img.dispatchEvent(new Event("load"));

      const zoomBtn = media.shadowRoot?.querySelector("button.img-btn") as HTMLButtonElement;
      const focusSpy = vi.spyOn(zoomBtn, "focus");
      zoomBtn.click();

      const hosts = document.querySelectorAll('[data-mk-overlay-host="lightbox"]');
      expect(hosts).toHaveLength(1);
      const dialog = hosts[0].shadowRoot?.querySelector("dialog") as HTMLDialogElement;
      expect(dialog.open).toBe(true);
      expect(hosts[0].shadowRoot?.querySelector("img")?.getAttribute("src")).toBe("https://cdn.example.com/full.png");

      const closeBtn = hosts[0].shadowRoot?.querySelector(".close-btn") as HTMLButtonElement;
      closeBtn.click();
      expect(dialog.open).toBe(false);
      expect(focusSpy).toHaveBeenCalledWith({ preventScroll: true });

      const fileMedia = document.createElement("mk-media") as MkMediaElement;
      fileMedia.src = VALID_MEDIA_DOC;
      fileMedia.name = "Spec.pdf";
      fileMedia.kind = "file";
      document.body.append(fileMedia);

      const saves: MkMediaSaveDetail[] = [];
      fileMedia.addEventListener("mk-save", (e) => saves.push((e as CustomEvent<MkMediaSaveDetail>).detail));
      const card = fileMedia.shadowRoot?.querySelector('a[part="file-card"]') as HTMLAnchorElement;
      card.click();

      expect(saves).toEqual([{ src: VALID_MEDIA_DOC, name: "Spec.pdf" }]);
      expect(bridge.filesSave).toHaveBeenCalledWith({ ref: VALID_MEDIA_DOC, name: "Spec.pdf" });
    } finally {
      restoreDialog();
    }
  });

  it("preserves empty alt=\"\" on decorative <mk-media> video poster and <mk-markdown> images while omitting empty title", () => {
    const video = document.createElement("mk-media") as MkMediaElement;
    video.src = "https://cdn.example.com/clip.mp4";
    video.kind = "video";
    video.poster = "https://cdn.example.com/poster.jpg";
    document.body.append(video);

    const posterImg = video.shadowRoot?.querySelector('[part="video-cover"] img') as HTMLImageElement | null;
    expect(posterImg).not.toBeNull();
    expect(posterImg?.hasAttribute("alt")).toBe(true);
    expect(posterImg?.getAttribute("alt")).toBe("");

    const md = document.createElement("mk-markdown") as MkMarkdownElement;
    md.content = "![](https://cdn.example.com/decorative.png)";
    document.body.append(md);

    const mdImg = md.querySelector("img");
    expect(mdImg).not.toBeNull();
    expect(mdImg?.hasAttribute("alt")).toBe(true);
    expect(mdImg?.getAttribute("alt")).toBe("");
    expect(mdImg?.hasAttribute("title")).toBe(false);
  });

  it("reserves known video width, height, preload, and aspect ratio in singleton lightbox before loadedmetadata and degrades when absent", () => {
    const restoreDialog = patchDialogProto();
    try {
      const sized = document.createElement("mk-media") as MkMediaElement;
      sized.src = "https://cdn.example.com/compressed.mp4";
      sized.kind = "video";
      sized.name = "compressed.mp4";
      sized.width = 1280;
      sized.height = 720;
      document.body.append(sized);

      const coverBtn = sized.shadowRoot?.querySelector('[part="video-cover"]') as HTMLButtonElement;
      coverBtn.click();

      const host = document.querySelector('[data-mk-overlay-host="lightbox"]') as HTMLElement;
      const video = host.shadowRoot?.querySelector("video") as HTMLVideoElement | null;
      expect(video).not.toBeNull();
      expect(video?.getAttribute("width")).toBe("1280");
      expect(video?.getAttribute("height")).toBe("720");
      expect(video?.getAttribute("preload")).toBe("auto");
      expect(video?.style.aspectRatio).toBe("1280 / 720");
      expect(video?.style.width).toContain("min(");
      expect(video?.style.width).toContain("1280px");
      expect(video?.style.height).toBe("auto");

      (host.shadowRoot?.querySelector(".close-btn") as HTMLButtonElement).click();

      sized.openPreview();
      const viaMethod = host.shadowRoot?.querySelector("video") as HTMLVideoElement | null;
      expect(viaMethod?.getAttribute("width")).toBe("1280");
      expect(viaMethod?.getAttribute("height")).toBe("720");
      expect(viaMethod?.style.aspectRatio).toBe("1280 / 720");
      expect(viaMethod?.style.height).toBe("auto");

      (host.shadowRoot?.querySelector(".close-btn") as HTMLButtonElement).click();

      window.morningKit.openLightbox({
        src: "https://cdn.example.com/wide.mp4",
        kind: "video",
        width: 2100,
        height: 900,
      });
      const wideVideo = host.shadowRoot?.querySelector("video") as HTMLVideoElement | null;
      expect(wideVideo?.getAttribute("width")).toBe("2100");
      expect(wideVideo?.getAttribute("height")).toBe("900");
      expect(wideVideo?.style.aspectRatio).toBe("2100 / 900");
      expect(wideVideo?.style.height).toBe("auto");
      expect(wideVideo?.style.width).toContain("2100px");

      (host.shadowRoot?.querySelector(".close-btn") as HTMLButtonElement).click();

      window.morningKit.openLightbox({
        src: "https://cdn.example.com/portrait.mp4",
        kind: "video",
        width: 900,
        height: 2100,
      });
      const portraitVideo = host.shadowRoot?.querySelector("video") as HTMLVideoElement | null;
      expect(portraitVideo?.getAttribute("width")).toBe("900");
      expect(portraitVideo?.getAttribute("height")).toBe("2100");
      expect(portraitVideo?.style.aspectRatio).toBe("900 / 2100");
      expect(portraitVideo?.style.height).toBe("auto");
      expect(portraitVideo?.style.width).toContain("900px");

      (host.shadowRoot?.querySelector(".close-btn") as HTMLButtonElement).click();

      const unsized = document.createElement("mk-media") as MkMediaElement;
      unsized.src = "https://cdn.example.com/unsized.mp4";
      unsized.kind = "video";
      document.body.append(unsized);
      unsized.openPreview();

      const fallbackVideo = host.shadowRoot?.querySelector("video") as HTMLVideoElement | null;
      expect(fallbackVideo).not.toBeNull();
      expect(fallbackVideo?.getAttribute("width")).toBeNull();
      expect(fallbackVideo?.getAttribute("height")).toBeNull();
      expect(fallbackVideo?.getAttribute("preload")).toBe("auto");
      expect(fallbackVideo?.style.aspectRatio).toBe("");
    } finally {
      restoreDialog();
    }
  });
});

describe("<mk-avatar>", () => {
  it("computes deterministic CJK-aware initials and hue, loads via 200px IO, clears errors on src change, and toggles aria-hidden", () => {
    (globalThis as { IntersectionObserver?: typeof IntersectionObserver }).IntersectionObserver = MockIntersectionObserver;

    expect(avatarInitials("【7769】迷住团购群")).toBe("迷");
    expect(avatarInitials("[77] Alice")).toBe("77");
    expect(avatarInitials("Alice Bob")).toBe("AB");
    expect(avatarHueOf("user_42")).toBe(avatarHueOf("user_42"));

    const avatar = document.createElement("mk-avatar") as MkAvatarElement;
    avatar.name = "Alice Bob";
    avatar.seed = "user_42";
    avatar.src = "https://cdn.example.com/a1.png";
    avatar.size = 40;
    avatar.shape = "rounded";
    document.body.append(avatar);

    expect(avatar.getAttribute("aria-hidden")).toBe("true");
    expect(avatar.shadowRoot?.querySelector('[part="initials"]')?.textContent).toBe("AB");
    expect(avatar.shadowRoot?.querySelector('[part="image"]')).toBeNull();

    const observer = MockIntersectionObserver.instances.find((o) => o.rootMargin === "200px");
    expect(observer).toBeDefined();
    observer?.trigger(avatar, true);

    const img1 = avatar.shadowRoot?.querySelector('img[part="image"]') as HTMLImageElement | null;
    expect(img1?.getAttribute("src")).toBe("https://cdn.example.com/a1.png");
    expect(img1?.getAttribute("referrerpolicy")).toBe("no-referrer");
    expect(img1?.hasAttribute("alt")).toBe(true);
    expect(img1?.getAttribute("alt")).toBe("");

    const errEvents: MkAvatarErrorDetail[] = [];
    avatar.addEventListener("mk-error", (e) => errEvents.push((e as CustomEvent<MkAvatarErrorDetail>).detail));
    img1?.dispatchEvent(new Event("error"));

    expect(errEvents).toEqual([{ src: "https://cdn.example.com/a1.png" }]);
    expect(avatar.shadowRoot?.querySelector('[part="image"]')).toBeNull();

    avatar.src = "https://cdn.example.com/a2.png";
    const img2 = avatar.shadowRoot?.querySelector('img[part="image"]') as HTMLImageElement | null;
    expect(img2?.getAttribute("src")).toBe("https://cdn.example.com/a2.png");

    avatar.setAttribute("aria-label", "Alice profile");
    expect(avatar.hasAttribute("aria-hidden")).toBe(false);
    expect(avatar.shadowRoot?.querySelector('[part="root"]')?.getAttribute("role")).toBe("img");
    expect(avatar.shadowRoot?.querySelector('[part="root"]')?.getAttribute("aria-label")).toBe("Alice profile");
  });
});
