// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import "./index";
import { installMorningDevHarness } from "./dev-harness";
import { resolveKitIcon } from "./icons/icons";

afterEach(() => {
  document.body.replaceChildren();
  vi.restoreAllMocks();
});

describe("Phase 4 morning-kit hooks, elements, icons, sanitizeHTML, and dev harness", () => {
  it("supports cancelable mk-keydown and openFilePicker(accept) on <mk-composer>", async () => {
    const choose = vi.fn().mockResolvedValue([]);
    const harness = installMorningDevHarness({ filesChoose: choose });
    try {
      const el = document.createElement("mk-composer");
      el.value = "hello";
      document.body.append(el);

      const submitSpy = vi.fn();
      const keydownSpy = vi.fn((e: Event) => {
        const ce = e as CustomEvent<MkComposerKeyDownDetail>;
        if (ce.detail.key === "Enter") ce.preventDefault();
      });
      el.addEventListener("mk-submit", submitSpy);
      el.addEventListener("mk-keydown", keydownSpy);

      const ta = el.shadowRoot?.querySelector("textarea");
      expect(ta).toBeTruthy();
      ta!.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true }));
      expect(keydownSpy).toHaveBeenCalledTimes(1);
      expect(submitSpy).not.toHaveBeenCalled();

      el.removeEventListener("mk-keydown", keydownSpy);
      ta!.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true }));
      expect(submitSpy).toHaveBeenCalledTimes(1);

      expect(el.attachments).toBe(false);
      await el.openFilePicker("image/*");
      expect(choose).toHaveBeenCalledWith({ accept: "image/*", multiple: true });
    } finally {
      harness.uninstall();
    }
  });

  it("exposes loadState and cancelable mk-media-click on <mk-media> and <mk-markdown>", () => {
    const media = document.createElement("mk-media");
    media.src = "https://example.com/photo.png";
    media.kind = "image";
    media.name = "Photo";
    const states: MkMediaLoadState[] = [];
    const clicks: MkMediaClickDetail[] = [];
    media.addEventListener("mk-load-state", (e) => states.push((e as CustomEvent<MkMediaLoadStateDetail>).detail.loadState));
    media.addEventListener("mk-media-click", (e) => {
      clicks.push((e as CustomEvent<MkMediaClickDetail>).detail);
      e.preventDefault();
    });
    document.body.append(media);
    expect(media.loadState).toBe("loading");

    const img = media.shadowRoot?.querySelector("img");
    expect(img).toBeTruthy();
    img!.dispatchEvent(new Event("load"));
    expect(media.loadState).toBe("loaded");
    expect(states).toContain("loaded");

    const previewBtn = media.shadowRoot?.querySelector<HTMLButtonElement>("button.img-btn");
    expect(previewBtn).toBeTruthy();
    previewBtn!.click();
    expect(clicks).toHaveLength(1);
    expect(clicks[0]).toMatchObject({ src: "https://example.com/photo.png", kind: "image", alt: "Photo" });
    expect(document.querySelector('[data-mk-overlay-host="lightbox"] dialog[open]')).toBeNull();

    const md = document.createElement("mk-markdown");
    md.mode = "doc";
    md.content = "![Banner](https://example.com/banner.png)";
    const mdClicks: MkMediaClickDetail[] = [];
    md.addEventListener("mk-media-click", (e) => mdClicks.push((e as CustomEvent<MkMediaClickDetail>).detail));
    document.body.append(md);
    expect(md.loadState).toBe("loading");
    const mdImg = md.querySelector("img");
    expect(mdImg).toBeTruthy();
    mdImg!.dispatchEvent(new Event("load"));
    expect(md.loadState).toBe("loaded");
    mdImg!.click();
    expect(mdClicks).toHaveLength(1);
    expect(mdClicks[0]).toMatchObject({ src: "https://example.com/banner.png", kind: "image", alt: "Banner" });
  });

  it("pauses all light and shadow DOM media via morningKit.pauseAllMedia()", () => {
    const lightVideo = document.createElement("video");
    Object.defineProperty(lightVideo, "paused", { value: false, configurable: true });
    const lightPause = vi.fn();
    lightVideo.pause = lightPause;
    document.body.append(lightVideo);

    const mediaEl = document.createElement("mk-media");
    mediaEl.src = "https://example.com/voice.mp3";
    mediaEl.kind = "audio";
    document.body.append(mediaEl);
    const shadowAudio = mediaEl.shadowRoot?.querySelector("audio");
    expect(shadowAudio).toBeTruthy();
    Object.defineProperty(shadowAudio!, "paused", { value: false, configurable: true });
    const shadowPause = vi.fn();
    shadowAudio!.pause = shadowPause;

    const count = window.morningKit.pauseAllMedia(document);
    expect(count).toBe(2);
    expect(lightPause).toHaveBeenCalledTimes(1);
    expect(shadowPause).toHaveBeenCalledTimes(1);
  });

  it("auto-closes <mk-menu> and blocks stale callbacks when contextRevision advances", () => {
    const harness = installMorningDevHarness({ context: { slot: "page", contextRevision: 1 } });
    try {
      const menu = document.createElement("mk-menu");
      menu.items = [{ id: "forward", label: "Forward", icon: "forward" }];
      const selected = vi.fn();
      menu.addEventListener("mk-select", selected);
      document.body.append(menu);

      menu.openAt(20, 20);
      expect(menu.open).toBe(true);

      harness.setContext({ sessionID: "sess-2" });
      expect(menu.open).toBe(false);

      menu.contextRevision = 5;
      menu.openAt(30, 30);
      expect(menu.open).toBe(true);
      const itemBtn = menu.shadowRoot?.querySelector<HTMLButtonElement>('[role="menuitem"]');
      expect(itemBtn).toBeTruthy();
      menu.contextRevision = 6;
      expect(menu.open).toBe(false);
      itemBtn!.click();
      expect(selected).not.toHaveBeenCalled();
    } finally {
      harness.uninstall();
    }
  });

  it("unwinds nested <mk-drawer> and <mk-lightbox> in strict LIFO order on Escape", () => {
    const drawerA = document.createElement("mk-drawer");
    drawerA.label = "Drawer A";
    const drawerB = document.createElement("mk-drawer");
    drawerB.label = "Drawer B";
    const lightbox = document.createElement("mk-lightbox");
    lightbox.items = [
      { src: "https://example.com/1.png", kind: "image", alt: "First" },
      { src: "https://example.com/2.png", kind: "image", alt: "Second" },
    ];
    document.body.append(drawerA, drawerB, lightbox);

    drawerA.show();
    drawerB.show();
    lightbox.show(0);

    expect(drawerA.open).toBe(true);
    expect(drawerB.open).toBe(true);
    expect(lightbox.open).toBe(true);

    document.dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowRight", bubbles: true, cancelable: true }));
    expect(lightbox.index).toBe(1);
    document.dispatchEvent(new KeyboardEvent("keydown", { key: "+", bubbles: true, cancelable: true }));
    expect(lightbox.zoom).toBe(1.25);
    lightbox.resetZoom();
    expect(lightbox.zoom).toBe(1);

    const downloadSpy = vi.fn((e: Event) => e.preventDefault());
    lightbox.addEventListener("mk-download", downloadSpy);
    lightbox.shadowRoot?.querySelector<HTMLButtonElement>('[part="download-btn"]')?.click();
    expect(downloadSpy).toHaveBeenCalledTimes(1);

    document.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true }));
    expect(lightbox.open).toBe(false);
    expect(drawerB.open).toBe(true);
    expect(drawerA.open).toBe(true);

    document.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true }));
    expect(drawerB.open).toBe(false);
    expect(drawerA.open).toBe(true);

    document.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true }));
    expect(drawerA.open).toBe(false);
  });

  it("keeps a newly opened <mk-lightbox> above a <mk-drawer> toggled 21+ times via shared z-index counter", () => {
    const drawer = document.createElement("mk-drawer");
    drawer.label = "Repeated Drawer";
    const lightbox = document.createElement("mk-lightbox");
    lightbox.src = "https://example.com/after-toggle.png";
    lightbox.kind = "image";
    document.body.append(drawer, lightbox);

    for (let i = 0; i < 21; i += 1) {
      drawer.show();
      drawer.close();
    }

    drawer.show();
    lightbox.show();

    const drawerZ = Number.parseInt(drawer.style.zIndex, 10);
    const lightboxZ = Number.parseInt(lightbox.style.zIndex, 10);
    expect(lightboxZ).toBeGreaterThan(drawerZ);

    document.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true }));
    expect(lightbox.open).toBe(false);
    expect(drawer.open).toBe(true);

    document.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true }));
    expect(drawer.open).toBe(false);
  });

  it("sanitizes untrusted HTML stripping scripts, event handlers, and javascript URLs", () => {
    const dirty = [
      `<p onclick="alert(1)" style="color:red">Safe <strong>text</strong></p>`,
      `<script>window.__pwned = 1;</script>`,
      `<img src="https://example.com/a.png" onerror="alert(2)" alt="ok">`,
      `<a href="javascript:alert(3)" target="_blank">Bad</a>`,
      `<a href="  java\tscript:alert(4)">Obfuscated</a>`,
      `<a href="https://example.com/doc" target="_blank">Good</a>`,
      `<iframe src="https://evil.example"></iframe>`,
      `<img src="data:image/svg+xml;base64,PHN2Zz4=" alt="svg">`,
    ].join("");

    const clean = window.morningKit.sanitizeHTML(dirty);
    expect(clean).toContain("<p>Safe <strong>text</strong></p>");
    expect(clean).not.toMatch(/<script/i);
    expect(clean).not.toMatch(/<iframe/i);
    expect(clean).not.toMatch(/onclick|onerror/i);
    expect(clean).not.toMatch(/javascript:/i);
    expect(clean).not.toContain("data:image/svg+xml");
    expect(clean).toContain('href="https://example.com/doc"');
    expect(clean).toContain('rel="noopener noreferrer"');
  });

  it("provides the 12+ newly added Lucide icons and aliases", () => {
    const required = [
      "search", "x", "close", "download", "copy", "forward", "reply",
      "pin", "pin-off", "bell-off", "mute", "users", "file", "image",
      "mic", "voice", "volume-2", "volume-x", "play", "pause",
      "zoom-in", "zoom-out", "arrow-left", "arrow-right", "check-check", "share-2",
    ];
    for (const name of required) {
      expect(resolveKitIcon(name), `missing icon ${name}`).toBeDefined();
    }
  });

  it("supports standalone KV patch, prefix pagination, and askAssistant in dev harness", async () => {
    const askSpy = vi.fn();
    const harness = installMorningDevHarness({
      initialKV: { "wm:1": "a", "wm:2": "b", "other:1": "c" },
      onAskAssistant: askSpy,
    });
    try {
      const events: MorningViewEvent[] = [];
      harness.bridge.onEvent((ev) => events.push(ev));

      const patch = await harness.bridge.kv.patch([
        { op: "set", key: "wm:1", value: "a2", expectedRevision: 1 },
        { op: "set", key: "wm:2", value: "conflict", expectedRevision: 99 },
        { op: "set", key: "wm:3", value: "c", expectedRevision: 0 },
      ]);
      expect(patch.items[0]).toMatchObject({ key: "wm:1", ok: true, version: 2 });
      expect(patch.items[1]).toMatchObject({ key: "wm:2", ok: false, conflict: true });
      expect(patch.items[2]).toMatchObject({ key: "wm:3", ok: true, version: 1 });
      expect(events).toHaveLength(1);
      expect(events[0]).toMatchObject({ type: "morning.kv.changed", data: { keys: ["wm:1", "wm:3"] } });

      const p1 = await harness.bridge.kv.list({ prefix: "wm:", limit: 2 });
      expect(p1.items.map((i) => i.key)).toEqual(["wm:1", "wm:2"]);
      expect(p1.nextCursor).toBe("wm:2");
      const p2 = await harness.bridge.kv.list({ prefix: "wm:", limit: 2, cursor: p1.nextCursor });
      expect(p2.items.map((i) => i.key)).toEqual(["wm:3"]);
      expect(p2.nextCursor).toBeUndefined();

      await harness.bridge.ui.askAssistant({ prompt: "Summarize", selection: "Row 1" });
      expect(askSpy).toHaveBeenCalledWith({ prompt: "Summarize", selection: "Row 1" });
    } finally {
      harness.uninstall();
    }
  });

  it("enables mk-media preview button even if a re-render occurs while loading and the detached img loads first", () => {
    const el = document.createElement("mk-media") as MkMediaElement;
    el.setAttribute("src", "https://example.com/race-sample.png");
    el.setAttribute("name", "Sample");
    document.body.append(el);

    const firstImg = el.shadowRoot!.querySelector('img[part="image"]') as HTMLImageElement;
    expect(firstImg).toBeTruthy();

    el.setAttribute("name", "Sample Updated");
    const secondImg = el.shadowRoot!.querySelector('img[part="image"]') as HTMLImageElement;
    const secondBtn = el.shadowRoot!.querySelector("button.img-btn") as HTMLButtonElement;
    expect(secondImg).not.toBe(firstImg);
    expect(secondBtn.disabled).toBe(true);

    firstImg.dispatchEvent(new Event("load"));
    secondImg.dispatchEvent(new Event("load"));

    expect(secondBtn.disabled).toBe(false);
    expect(secondImg.classList.contains("hl")).toBe(false);
    expect(el.loadState).toBe("loaded");
  });
});
