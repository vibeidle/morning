// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import "./index";

function spyVideoSrcAssignments(): { assigned: Array<{ el: HTMLVideoElement; value: string }>; restore: () => void } {
  const desc = Object.getOwnPropertyDescriptor(HTMLMediaElement.prototype, "src");
  const assigned: Array<{ el: HTMLVideoElement; value: string }> = [];
  Object.defineProperty(HTMLMediaElement.prototype, "src", {
    configurable: true,
    enumerable: true,
    get() {
      return desc?.get ? desc.get.call(this) : (this as HTMLElement).getAttribute("src") ?? "";
    },
    set(value: string) {
      if ((this as HTMLElement).tagName === "VIDEO") {
        assigned.push({ el: this as HTMLVideoElement, value: String(value) });
      }
      if (desc?.set) desc.set.call(this, value);
      else (this as HTMLElement).setAttribute("src", String(value));
    },
  });
  return {
    assigned,
    restore: () => {
      if (desc) Object.defineProperty(HTMLMediaElement.prototype, "src", desc);
    },
  };
}

afterEach(() => {
  document.body.replaceChildren();
  vi.restoreAllMocks();
});

describe("<mk-lightbox>", () => {
  it("renders idempotently on non-0 open, prev/next switches, and React items/index writeback without redundant src writes or pause()", () => {
    const srcSpy = spyVideoSrcAssignments();
    const playSpy = vi.spyOn(HTMLMediaElement.prototype, "play").mockImplementation(() => Promise.resolve());
    const pauseSpy = vi.spyOn(HTMLMediaElement.prototype, "pause").mockImplementation(() => {});
    const loadSpy = vi.spyOn(HTMLMediaElement.prototype, "load").mockImplementation(() => {});

    try {
      const items: MkLightboxItem[] = [
        { src: "https://example.com/v0.mp4", kind: "video", alt: "Video 0" },
        { src: "https://example.com/v1.mp4", kind: "video", alt: "Video 1", poster: "https://example.com/p1.jpg" },
      ];
      const lb = document.createElement("mk-lightbox");
      const lbPauseSpy = vi.spyOn(lb, "pause");
      lb.items = items;
      document.body.append(lb);

      lb.show(1);
      expect(srcSpy.assigned.map((a) => a.value)).toEqual(["https://example.com/v1.mp4"]);
      const v1 = lb.shadowRoot!.querySelector("video")!;
      expect(v1).toBeTruthy();
      expect(v1.autoplay).toBe(true);
      expect(v1.controls).toBe(true);
      expect(v1.playsInline).toBe(true);
      expect(playSpy).toHaveBeenCalledTimes(1);
      expect(lbPauseSpy).not.toHaveBeenCalled();
      expect(pauseSpy).not.toHaveBeenCalled();

      lb.items = items.map((item) => ({ ...item }));
      lb.index = 1;
      lb.setAttribute("index", "1");

      expect(lb.shadowRoot!.querySelector("video")).toBe(v1);
      expect(srcSpy.assigned).toHaveLength(1);
      expect(lbPauseSpy).not.toHaveBeenCalled();
      expect(pauseSpy).not.toHaveBeenCalled();

      lb.prev();
      expect(pauseSpy).toHaveBeenCalledTimes(1);
      expect(loadSpy).toHaveBeenCalledTimes(1);
      expect(v1.hasAttribute("src")).toBe(false);
      expect(srcSpy.assigned.map((a) => a.value)).toEqual([
        "https://example.com/v1.mp4",
        "https://example.com/v0.mp4",
      ]);
      const v0 = lb.shadowRoot!.querySelector("video")!;
      expect(v0).not.toBe(v1);

      pauseSpy.mockClear();
      lbPauseSpy.mockClear();
      lb.items = items.map((item) => ({ ...item }));
      lb.index = 0;
      expect(lb.shadowRoot!.querySelector("video")).toBe(v0);
      expect(srcSpy.assigned).toHaveLength(2);
      expect(lbPauseSpy).not.toHaveBeenCalled();
      expect(pauseSpy).not.toHaveBeenCalled();

      lb.next();
      expect(srcSpy.assigned.map((a) => a.value)).toEqual([
        "https://example.com/v1.mp4",
        "https://example.com/v0.mp4",
        "https://example.com/v1.mp4",
      ]);
    } finally {
      srcSpy.restore();
    }
  });

  it("releases video handles with removeAttribute('src') + load() on close, switch, and disconnect without triggering error UI", () => {
    vi.spyOn(HTMLMediaElement.prototype, "play").mockImplementation(() => undefined as unknown as Promise<void>);
    const pauseSpy = vi.spyOn(HTMLMediaElement.prototype, "pause").mockImplementation(() => {});
    const loadSpy = vi.spyOn(HTMLMediaElement.prototype, "load").mockImplementation(function (this: HTMLMediaElement) {
      this.dispatchEvent(new Event("error"));
    });

    const lb = document.createElement("mk-lightbox");
    lb.items = [
      { src: "https://example.com/clip-a.mp4", kind: "video", alt: "Clip A", loop: true, muted: true },
      { src: "https://example.com/clip-b.mp4", kind: "video", alt: "Clip B" },
    ];
    document.body.append(lb);
    lb.show(0);

    const videoA = lb.shadowRoot!.querySelector("video")!;
    expect(videoA.loop).toBe(true);
    expect(videoA.muted).toBe(true);

    lb.next();
    expect(pauseSpy).toHaveBeenCalledTimes(1);
    expect(videoA.hasAttribute("src")).toBe(false);
    expect(loadSpy).toHaveBeenCalledTimes(1);
    expect(lb.shadowRoot!.querySelector('[part="error"]')).toBeNull();
    const videoB = lb.shadowRoot!.querySelector("video")!;
    expect(videoB).toBeTruthy();

    lb.close();
    expect(pauseSpy).toHaveBeenCalledTimes(2);
    expect(videoB.hasAttribute("src")).toBe(false);
    expect(loadSpy).toHaveBeenCalledTimes(2);
    expect(lb.shadowRoot!.querySelector('[part="error"]')).toBeNull();
    expect(lb.shadowRoot!.querySelector('[part="stage"]')?.childElementCount).toBe(0);

    lb.show(0);
    const videoA2 = lb.shadowRoot!.querySelector("video")!;
    lb.remove();
    expect(pauseSpy).toHaveBeenCalledTimes(3);
    expect(videoA2.hasAttribute("src")).toBe(false);
    expect(loadSpy).toHaveBeenCalledTimes(3);
    expect(lb.shadowRoot!.querySelector('[part="error"]')).toBeNull();
  });

  it("handles autoplay promise rejection and jsdom undefined play() safely", async () => {
    const rejectSpy = vi.spyOn(HTMLMediaElement.prototype, "play").mockImplementation(() => Promise.reject(new Error("Autoplay blocked")));
    vi.spyOn(HTMLMediaElement.prototype, "pause").mockImplementation(() => {});
    vi.spyOn(HTMLMediaElement.prototype, "load").mockImplementation(() => {});

    const lb = document.createElement("mk-lightbox");
    lb.items = [{ src: "https://example.com/auto.mp4", kind: "video", alt: "Auto" }];
    document.body.append(lb);
    lb.show(0);
    expect(rejectSpy).toHaveBeenCalledTimes(1);
    await Promise.resolve();

    lb.close();
    rejectSpy.mockImplementation(() => undefined as unknown as Promise<void>);
    lb.show(0);
    expect(rejectSpy).toHaveBeenCalledTimes(2);
  });

  it("ignores +, =, -, and 0 zoom keyboard shortcuts on videos while allowing them on images", () => {
    vi.spyOn(HTMLMediaElement.prototype, "play").mockImplementation(() => Promise.resolve());
    vi.spyOn(HTMLMediaElement.prototype, "pause").mockImplementation(() => {});
    vi.spyOn(HTMLMediaElement.prototype, "load").mockImplementation(() => {});

    const lb = document.createElement("mk-lightbox");
    lb.items = [
      { src: "https://example.com/clip.mp4", kind: "video", alt: "Clip" },
      { src: "https://example.com/pic.png", kind: "image", alt: "Pic" },
    ];
    document.body.append(lb);
    lb.show(0);

    for (const key of ["+", "=", "-", "0"]) {
      const ev = new KeyboardEvent("keydown", { key, bubbles: true, cancelable: true });
      document.dispatchEvent(ev);
      expect(ev.defaultPrevented).toBe(false);
      expect(lb.zoom).toBe(1);
    }

    lb.next();
    const zoomInEv = new KeyboardEvent("keydown", { key: "+", bubbles: true, cancelable: true });
    document.dispatchEvent(zoomInEv);
    expect(zoomInEv.defaultPrevented).toBe(true);
    expect(lb.zoom).toBe(1.25);

    const zoomResetEv = new KeyboardEvent("keydown", { key: "0", bubbles: true, cancelable: true });
    document.dispatchEvent(zoomResetEv);
    expect(zoomResetEv.defaultPrevented).toBe(true);
    expect(lb.zoom).toBe(1);
  });

  it("shows loading indicator and error UI with working force-rebuild Retry for both images and videos", () => {
    vi.spyOn(HTMLMediaElement.prototype, "play").mockImplementation(() => Promise.resolve());
    vi.spyOn(HTMLMediaElement.prototype, "pause").mockImplementation(() => {});
    vi.spyOn(HTMLMediaElement.prototype, "load").mockImplementation(() => {});

    const lb = document.createElement("mk-lightbox");
    lb.items = [
      { src: "https://example.com/photo.png", kind: "image", alt: "Photo" },
      { src: "https://example.com/movie.mp4", kind: "video", alt: "Movie" },
    ];
    document.body.append(lb);
    lb.show(0);

    expect(lb.shadowRoot!.querySelector('[part="loading"]')).toBeTruthy();
    const img1 = lb.shadowRoot!.querySelector("img")!;
    img1.dispatchEvent(new Event("error"));
    expect(lb.shadowRoot!.querySelector('[part="loading"]')).toBeNull();
    const imgRetry = lb.shadowRoot!.querySelector<HTMLButtonElement>('[part="retry-btn"]');
    expect(imgRetry).toBeTruthy();

    imgRetry!.click();
    const img2 = lb.shadowRoot!.querySelector("img")!;
    expect(img2).toBeTruthy();
    expect(img2).not.toBe(img1);
    expect(lb.shadowRoot!.querySelector('[part="loading"]')).toBeTruthy();
    img2.dispatchEvent(new Event("load"));
    expect(lb.shadowRoot!.querySelector('[part="loading"]')).toBeNull();

    lb.next();
    expect(lb.shadowRoot!.querySelector('[part="loading"]')).toBeTruthy();
    const vid1 = lb.shadowRoot!.querySelector("video")!;
    vid1.dispatchEvent(new Event("error"));
    expect(lb.shadowRoot!.querySelector('[part="loading"]')).toBeNull();
    const vidRetry = lb.shadowRoot!.querySelector<HTMLButtonElement>('[part="retry-btn"]');
    expect(vidRetry).toBeTruthy();

    vidRetry!.click();
    const vid2 = lb.shadowRoot!.querySelector("video")!;
    expect(vid2).toBeTruthy();
    expect(vid2).not.toBe(vid1);
    expect(lb.shadowRoot!.querySelector('[part="loading"]')).toBeTruthy();
    vid2.dispatchEvent(new Event("canplay"));
    expect(lb.shadowRoot!.querySelector('[part="loading"]')).toBeNull();
  });

  it("renders previewSrc immediately, preserves zoom on high-res swap, and offers retry on high-res error", () => {
    const lb = document.createElement("mk-lightbox");
    lb.items = [
      {
        src: "https://example.com/full.jpg",
        previewSrc: "https://example.com/thumb.jpg",
        kind: "image",
        alt: "Progressive Photo",
      },
    ];
    document.body.append(lb);
    lb.show(0);

    const stage = lb.shadowRoot!.querySelector('[part="stage"]')!;
    const previewImg = stage.querySelector<HTMLImageElement>('[part="preview-image"]')!;
    const fullImg = stage.querySelector<HTMLImageElement>('[part="image"]')!;
    expect(previewImg).toBeTruthy();
    expect(previewImg.src).toBe("https://example.com/thumb.jpg");
    expect(fullImg).toBeTruthy();
    expect(fullImg.src).toBe("https://example.com/full.jpg");
    expect(stage.querySelector('[part="loading"]')).toBeTruthy();

    lb.zoomIn();
    expect(lb.zoom).toBe(1.25);
    expect(previewImg.style.transform).toBe("scale(1.25)");

    fullImg.dispatchEvent(new Event("load"));
    expect(stage.querySelector('[part="preview-image"]')).toBeNull();
    expect(stage.querySelector('[part="loading"]')).toBeNull();
    const visibleImg = stage.querySelector<HTMLImageElement>("img")!;
    expect(visibleImg).toBe(fullImg);
    expect(visibleImg.classList.contains("hl")).toBe(false);
    expect(visibleImg.style.transform).toBe("scale(1.25)");

    lb.close();
    lb.show(0);
    const preview2 = stage.querySelector<HTMLImageElement>('[part="preview-image"]')!;
    const full2 = stage.querySelector<HTMLImageElement>('[part="image"]')!;
    full2.dispatchEvent(new Event("error"));
    expect(stage.querySelector('[part="preview-image"]')).toBe(preview2);
    const retryBtn = stage.querySelector<HTMLButtonElement>('[part="retry-btn"]')!;
    expect(retryBtn).toBeTruthy();

    retryBtn.click();
    const full3 = stage.querySelector<HTMLImageElement>('[part="image"]')!;
    expect(full3).toBeTruthy();
    expect(full3).not.toBe(full2);
  });

  it("coalesces React controlled open -> index -> items updates on first open and reopen without mounting wrong items", async () => {
    const srcSpy = spyVideoSrcAssignments();
    const playedSrcs: string[] = [];
    const playSpy = vi.spyOn(HTMLMediaElement.prototype, "play").mockImplementation(function (this: HTMLMediaElement) {
      playedSrcs.push(this.getAttribute("src") ?? "");
      return Promise.resolve();
    });
    const pauseSpy = vi.spyOn(HTMLMediaElement.prototype, "pause").mockImplementation(() => {});
    const loadSpy = vi.spyOn(HTMLMediaElement.prototype, "load").mockImplementation(() => {});

    try {
      const items: MkLightboxItem[] = [
        { src: "https://example.com/v0.mp4", kind: "video", alt: "Video 0" },
        { src: "https://example.com/v1.mp4", kind: "video", alt: "Video 1" },
        { src: "https://example.com/v2.mp4", kind: "video", alt: "Video 2" },
      ];

      const lb = document.createElement("mk-lightbox");
      lb.open = false;
      lb.index = 0;
      lb.items = [];
      document.body.append(lb);

      lb.open = true;
      lb.index = 1;
      lb.items = items.map((item) => ({ ...item }));
      queueMicrotask(() => {
        lb.items = items.map((item) => ({ ...item }));
        lb.index = 1;
        lb.open = true;
      });

      await Promise.resolve();
      await Promise.resolve();

      expect(lb.index).toBe(1);
      expect(srcSpy.assigned.map((a) => a.value)).toEqual(["https://example.com/v1.mp4"]);
      expect(playedSrcs).toEqual(["https://example.com/v1.mp4"]);
      expect(playSpy).toHaveBeenCalledTimes(1);
      expect(pauseSpy).not.toHaveBeenCalled();

      lb.next();
      expect(lb.index).toBe(2);
      expect(srcSpy.assigned.map((a) => a.value)).toEqual([
        "https://example.com/v1.mp4",
        "https://example.com/v2.mp4",
      ]);

      lb.open = false;
      expect(lb.shadowRoot!.querySelector("video")).toBeNull();
      srcSpy.assigned.length = 0;
      playedSrcs.length = 0;
      playSpy.mockClear();
      pauseSpy.mockClear();
      loadSpy.mockClear();

      lb.open = true;
      lb.index = 1;
      lb.items = items.map((item) => ({ ...item }));

      await Promise.resolve();
      await Promise.resolve();

      expect(lb.index).toBe(1);
      expect(srcSpy.assigned.map((a) => a.value)).toEqual(["https://example.com/v1.mp4"]);
      expect(playedSrcs).toEqual(["https://example.com/v1.mp4"]);
      expect(playSpy).toHaveBeenCalledTimes(1);
      expect(pauseSpy).not.toHaveBeenCalled();
      expect(loadSpy).not.toHaveBeenCalled();

      lb.open = false;
      srcSpy.assigned.length = 0;
      playedSrcs.length = 0;
      lb.open = true;
      lb.index = 0;
      lb.open = false;
      await Promise.resolve();
      expect(srcSpy.assigned).toHaveLength(0);
      expect(playedSrcs).toHaveLength(0);
    } finally {
      srcSpy.restore();
    }
  });

  it("syncs zoom transform, toolbar label, and alt/aria-label when adjacent items reuse the same media signature", async () => {
    vi.spyOn(HTMLMediaElement.prototype, "play").mockImplementation(() => Promise.resolve());
    vi.spyOn(HTMLMediaElement.prototype, "pause").mockImplementation(() => {});
    vi.spyOn(HTMLMediaElement.prototype, "load").mockImplementation(() => {});

    const sameImageUrl = "https://example.com/shared.png";
    const imageItems: MkLightboxItem[] = [
      { src: sameImageUrl, kind: "image", alt: "first" },
      { src: sameImageUrl, kind: "image", alt: "second" },
    ];
    const lb = document.createElement("mk-lightbox");
    lb.items = imageItems;
    document.body.append(lb);

    lb.show(0);
    const img0 = lb.shadowRoot!.querySelector<HTMLImageElement>("img")!;
    const zoomLabel = lb.shadowRoot!.querySelector<HTMLButtonElement>('[part="zoom-reset-btn"]')!;
    expect(img0.alt).toBe("first");
    expect(zoomLabel.textContent).toBe("100%");

    lb.zoomIn();
    expect(lb.zoom).toBe(1.25);
    expect(img0.style.transform).toBe("scale(1.25)");
    expect(zoomLabel.textContent).toBe("125%");

    lb.items = imageItems.map((item) => ({ ...item }));
    await Promise.resolve();
    expect(lb.shadowRoot!.querySelector("img")).toBe(img0);
    expect(lb.zoom).toBe(1.25);
    expect(img0.style.transform).toBe("scale(1.25)");
    expect(zoomLabel.textContent).toBe("125%");

    lb.next();
    expect(lb.index).toBe(1);
    expect(lb.zoom).toBe(1);
    expect(lb.shadowRoot!.querySelector("img")).toBe(img0);
    expect(img0.style.transform).toBe("");
    expect(zoomLabel.textContent).toBe("100%");
    expect(img0.alt).toBe("second");

    const sameVideoUrl = "https://example.com/shared.mp4";
    lb.close();
    lb.items = [
      { src: sameVideoUrl, kind: "video", alt: "clip-one" },
      { src: sameVideoUrl, kind: "video", alt: "clip-two" },
    ];
    lb.show(0);
    const vid0 = lb.shadowRoot!.querySelector("video")!;
    expect(vid0.getAttribute("aria-label")).toBe("clip-one");

    lb.next();
    expect(lb.shadowRoot!.querySelector("video")).toBe(vid0);
    expect(vid0.getAttribute("aria-label")).toBe("clip-two");
  });

  it("defers index clamping across shorter-to-longer album reopens for both attribute and pure React prop orders, and clamps genuinely out-of-bounds indices on render", async () => {
    const srcSpy = spyVideoSrcAssignments();
    const playedSrcs: string[] = [];
    const playSpy = vi.spyOn(HTMLMediaElement.prototype, "play").mockImplementation(function (this: HTMLMediaElement) {
      playedSrcs.push(this.getAttribute("src") ?? "");
      return Promise.resolve();
    });
    vi.spyOn(HTMLMediaElement.prototype, "pause").mockImplementation(() => {});
    vi.spyOn(HTMLMediaElement.prototype, "load").mockImplementation(() => {});

    try {
      const v0: MkLightboxItem = { src: "https://example.com/v0.mp4", kind: "video", alt: "clip0" };
      const v1: MkLightboxItem = { src: "https://example.com/v1.mp4", kind: "video", alt: "clip1" };
      const v2: MkLightboxItem = { src: "https://example.com/v2.mp4", kind: "video", alt: "clip2" };
      const v3: MkLightboxItem = { src: "https://example.com/v3.mp4", kind: "video", alt: "clip3" };

      const lb = document.createElement("mk-lightbox");
      document.body.append(lb);

      lb.items = [v3];
      lb.show(0);
      lb.close();

      srcSpy.assigned.length = 0;
      playedSrcs.length = 0;
      playSpy.mockClear();

      lb.setAttribute("index", "1");
      lb.items = [v0, v1, v2];
      lb.setAttribute("open", "");
      await Promise.resolve();

      const attrVideo = lb.shadowRoot!.querySelector("video")!;
      const counter = lb.shadowRoot!.querySelector('[part="counter"]')!;
      expect(lb.index).toBe(1);
      expect(lb.getAttribute("index")).toBe("1");
      expect(srcSpy.assigned.map((a) => a.value)).toEqual(["https://example.com/v1.mp4"]);
      expect(playedSrcs).toEqual(["https://example.com/v1.mp4"]);
      expect(playSpy).toHaveBeenCalledTimes(1);
      expect(attrVideo.getAttribute("aria-label")).toBe("clip1");
      expect(counter.textContent).toBe("2 / 3");

      lb.close();
      lb.items = [v3];
      lb.open = true;
      lb.index = 0;
      await Promise.resolve();
      lb.open = false;

      srcSpy.assigned.length = 0;
      playedSrcs.length = 0;
      playSpy.mockClear();

      lb.open = true;
      lb.index = 1;
      lb.items = [v0, v1, v2];
      await Promise.resolve();

      const propVideo = lb.shadowRoot!.querySelector("video")!;
      expect(lb.index).toBe(1);
      expect(lb.getAttribute("index")).toBe("1");
      expect(srcSpy.assigned.map((a) => a.value)).toEqual(["https://example.com/v1.mp4"]);
      expect(playedSrcs).toEqual(["https://example.com/v1.mp4"]);
      expect(playSpy).toHaveBeenCalledTimes(1);
      expect(propVideo.getAttribute("aria-label")).toBe("clip1");
      expect(counter.textContent).toBe("2 / 3");

      lb.open = false;
      srcSpy.assigned.length = 0;
      playedSrcs.length = 0;
      playSpy.mockClear();

      lb.open = true;
      lb.index = 9;
      lb.items = [v0, v1, v2];
      await Promise.resolve();

      const clampedVideo = lb.shadowRoot!.querySelector("video")!;
      expect(lb.index).toBe(2);
      expect(lb.getAttribute("index")).toBe("2");
      expect(srcSpy.assigned.map((a) => a.value)).toEqual(["https://example.com/v2.mp4"]);
      expect(playedSrcs).toEqual(["https://example.com/v2.mp4"]);
      expect(playSpy).toHaveBeenCalledTimes(1);
      expect(clampedVideo.getAttribute("aria-label")).toBe("clip2");
      expect(counter.textContent).toBe("3 / 3");
    } finally {
      srcSpy.restore();
    }
  });
});
