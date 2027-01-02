// @vitest-environment jsdom
import { readdirSync, readFileSync } from "node:fs";
import { dirname, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import vm from "node:vm";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import "./index";
import { parseFileReference } from "../lib/file-reference";
import { externalHref, externalNavigationHref } from "../lib/url-policy";
import { decodeHtmlEntities } from "./core/entities";
import { resolveMarkdownLink } from "./core/url";

const VALID_UUID7_FILE = "file_0000000000e008000000000000";
const VALID_MEDIA_MP4 = `media://${VALID_UUID7_FILE}.mp4`;
const VALID_MEDIA_PNG = `media://${VALID_UUID7_FILE}.png`;
const VALID_MEDIA_DOC = `media://${VALID_UUID7_FILE}/report.pdf`;

const CLOSED_MD_TAGS = new Set([
  "p", "br", "strong", "em", "del", "code", "pre", "blockquote",
  "ul", "ol", "li", "input", "h1", "h2", "h3", "h4", "h5", "h6",
  "hr", "table", "thead", "tbody", "tr", "th", "td", "a", "span", "div", "img", "mk-media",
]);

function loadBridgeFilesUrl(): (ref: string) => string {
  const here = dirname(fileURLToPath(import.meta.url));
  const bridgeSrc = readFileSync(resolve(here, "../../../internal/base/pluginview/bridge.js"), "utf8");
  const sandbox: Record<string, unknown> = {
    window: {},
    document: {
      baseURI: "https://morning.local/api/v1/views/channel/ch_1/abc",
      documentElement: { style: {}, dataset: {}, classList: { toggle() {} }, toggleAttribute() {} },
      addEventListener() {},
    },
    parent: { postMessage() {} },
    MessageChannel: class {
      port1 = { postMessage() {}, onmessage: null };
      port2 = {};
    },
    addEventListener() {},
    console: { error() {} },
    URL,
    TextEncoder,
    BigInt,
    ErrorEvent: globalThis.ErrorEvent ?? Event,
    Object,
    Set,
    Map,
    Promise,
    String,
    Number,
    Boolean,
    Array,
    Error,
    RegExp,
    Math,
  };
  sandbox.window = sandbox;
  vm.runInNewContext(bridgeSrc, sandbox);
  const bridge = (sandbox.window as { morning: MorningViewBridge }).morning;
  return bridge.files.url;
}

const canonicalBridgeFilesUrl = loadBridgeFilesUrl();

interface MockBridgeHandles {
  filesUrl: ReturnType<typeof vi.fn>;
  filesSave: ReturnType<typeof vi.fn>;
  openExternal: ReturnType<typeof vi.fn>;
  toast: ReturnType<typeof vi.fn>;
}

function installMockBridge(): MockBridgeHandles {
  const filesUrl = vi.fn((ref: string) => canonicalBridgeFilesUrl(ref));
  const filesSave = vi.fn(async () => {});
  const openExternal = vi.fn(async () => {});
  const toast = vi.fn(async () => {});
  Object.defineProperty(window, "morning", {
    configurable: true,
    value: {
      files: { url: filesUrl, save: filesSave },
      openExternal,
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
  return { filesUrl, filesSave, openExternal, toast };
}

function removeMockBridge(): void {
  delete (window as { morning?: unknown }).morning;
}

function assertClosedElementSet(root: Element): void {
  for (const el of root.querySelectorAll("*")) {
    const tag = el.tagName.toLowerCase();
    expect(CLOSED_MD_TAGS.has(tag), `disallowed tag <${tag}> emitted`).toBe(true);
    if (tag === "input") {
      expect(el.getAttribute("type")).toBe("checkbox");
      expect((el as HTMLInputElement).disabled).toBe(true);
    }
    for (const attr of [...el.attributes]) {
      expect(attr.name.toLowerCase().startsWith("on"), `event handler attr ${attr.name}`).toBe(false);
    }
  }
}

let bridgeHandles: MockBridgeHandles;

beforeEach(() => {
  bridgeHandles = installMockBridge();
});

afterEach(() => {
  document.body.replaceChildren();
  removeMockBridge();
  vi.restoreAllMocks();
});

describe("L-008 security roundtrip and adversarial vectors (>= 20 vectors)", () => {
  it("neutralizes >= 20 adversarial HTML, URI, entity, traversal, and size vectors with L-008 consumer parity", () => {
    const vectors: Array<{
      name: string;
      md: string;
      check: (el: MkMarkdownElement) => void;
    }> = [
      {
        name: "1. raw <script> block renders as literal text",
        md: "<script>alert(1)</script>",
        check: (el) => {
          expect(el.querySelector("script")).toBeNull();
          expect(el.textContent).toContain("<script>alert(1)</script>");
        },
      },
      {
        name: "2. inline <img onerror> renders as literal text",
        md: "before <img src=x onerror=alert(1)> after",
        check: (el) => {
          expect(el.querySelector("img")).toBeNull();
          expect(el.textContent).toContain("<img src=x onerror=alert(1)>");
        },
      },
      {
        name: "3. inline <svg onload> renders as literal text",
        md: "<svg onload=alert(1)></svg>",
        check: (el) => {
          expect(el.querySelector("svg")).toBeNull();
          expect(el.textContent).toContain("<svg onload=alert(1)>");
        },
      },
      {
        name: "4. javascript: link rejected",
        md: "[click](javascript:alert(1))",
        check: (el) => {
          expect(el.querySelector("a")).toBeNull();
          expect(el.querySelector("span")?.textContent).toBe("click");
          expect(externalNavigationHref("javascript:alert(1)")).toBeUndefined();
        },
      },
      {
        name: "5. mixed-case JaVaScRiPt: link rejected",
        md: "[mix](JaVaScRiPt:alert(1))",
        check: (el) => {
          expect(el.querySelector("a")).toBeNull();
          expect(el.querySelector("span")?.textContent).toBe("mix");
          expect(externalNavigationHref("JaVaScRiPt:alert(1)")).toBeUndefined();
        },
      },
      {
        name: "6. control-char java\\tscript: link rejected",
        md: "[tab](<java\tscript:alert(1)>)",
        check: (el) => {
          expect(el.querySelector("a")).toBeNull();
          expect(externalNavigationHref("java\tscript:alert(1)")).toBeUndefined();
        },
      },
      {
        name: "7. entity-encoded tab java&#9;script: rejected after entity decode",
        md: "[etab](java&#9;script:alert(1))",
        check: (el) => {
          expect(el.querySelector("a")).toBeNull();
          expect(externalNavigationHref(decodeHtmlEntities("java&#9;script:alert(1)"))).toBeUndefined();
        },
      },
      {
        name: "8. hex entity &#x6A;avascript: decoded and rejected",
        md: "[hex](&#x6A;avascript:alert(1))",
        check: (el) => {
          expect(el.querySelector("a")).toBeNull();
          expect(externalNavigationHref(decodeHtmlEntities("&#x6A;avascript:alert(1)"))).toBeUndefined();
        },
      },
      {
        name: "9. decimal entity &#106;avascript: decoded and rejected",
        md: "[dec](&#106;avascript:alert(1))",
        check: (el) => {
          expect(el.querySelector("a")).toBeNull();
          expect(externalNavigationHref(decodeHtmlEntities("&#106;avascript:alert(1)"))).toBeUndefined();
        },
      },
      {
        name: "10. entity-encoded valid https&#58;//example.com decoded and admitted identically to externalNavigationHref",
        md: "[ok](https&#58;//example.com/docs#intro)",
        check: (el) => {
          const a = el.querySelector("a");
          expect(a).not.toBeNull();
          expect(a?.getAttribute("href")).toBe("https://example.com/docs#intro");
          expect(externalNavigationHref("https://example.com/docs#intro")).toBe("https://example.com/docs#intro");
        },
      },
      {
        name: "11. text entity &copy; decodes to © without parsing HTML",
        md: "Copyright &copy; 2026 &amp; &lt;b&gt;bold&lt;/b&gt;",
        check: (el) => {
          expect(el.querySelector("b")).toBeNull();
          expect(el.textContent).toBe("Copyright © 2026 & <b>bold</b>");
        },
      },
      {
        name: "12. codespan does NOT decode HTML entities",
        md: "inline `c &amp; <i>` end",
        check: (el) => {
          const code = el.querySelector("code");
          expect(code?.textContent).toBe("c &amp; <i>");
          expect(el.querySelector("i")).toBeNull();
        },
      },
      {
        name: "13. fenced code block does NOT decode HTML entities",
        md: "```html\n&copy; <script>x</script>\n```",
        check: (el) => {
          const code = el.querySelector("pre > code");
          expect(code?.textContent).toBe("&copy; <script>x</script>");
          expect(el.querySelector("script")).toBeNull();
        },
      },
      {
        name: "14. credentialed URL https://user:pass@example.com rejected by both kit and externalNavigationHref",
        md: "[cred](https://user:pass@example.com/secret)",
        check: (el) => {
          expect(el.querySelector("a")).toBeNull();
          expect(externalNavigationHref("https://user:pass@example.com/secret")).toBeUndefined();
        },
      },
      {
        name: "15. data: URI rejected",
        md: "[data](data:text/html,<script>alert(1)</script>)",
        check: (el) => {
          expect(el.querySelector("a")).toBeNull();
          expect(el.querySelector("script")).toBeNull();
        },
      },
      {
        name: "16. blob: URI rejected",
        md: "[blob](blob:https://example.com/1234)",
        check: (el) => {
          expect(el.querySelector("a")).toBeNull();
        },
      },
      {
        name: "17. file: URI rejected",
        md: "[file](file:///etc/passwd)",
        check: (el) => {
          expect(el.querySelector("a")).toBeNull();
        },
      },
      {
        name: "18. mygo: URI rejected",
        md: "[mygo](mygo://localhost/api/v1/me)",
        check: (el) => {
          expect(el.querySelector("a")).toBeNull();
        },
      },
      {
        name: "19. malformed media://123 rejected with 0 files.save calls",
        md: "[bad](media://123)",
        check: (el) => {
          expect(el.querySelector("a")).toBeNull();
          expect(parseFileReference("media://123")).toBeUndefined();
          expect(() => canonicalBridgeFilesUrl("media://123")).toThrow();
          expect(bridgeHandles.filesSave).not.toHaveBeenCalled();
        },
      },
      {
        name: "20. path traversal media://../etc/passwd rejected",
        md: "[trav](media://../etc/passwd)",
        check: (el) => {
          expect(el.querySelector("a")).toBeNull();
          expect(() => canonicalBridgeFilesUrl("media://../etc/passwd")).toThrow();
        },
      },
      {
        name: "21. encoded dot-dot traversal media://<uuidv7>/%2e%2e rejected",
        md: `[dotdot](media://${VALID_UUID7_FILE}/%2e%2e)`,
        check: (el) => {
          expect(el.querySelector("a")).toBeNull();
          expect(() => canonicalBridgeFilesUrl(`media://${VALID_UUID7_FILE}/%2e%2e`)).toThrow();
        },
      },
      {
        name: "22. encoded slash media://<uuidv7>/a%2fb rejected",
        md: `[slash](media://${VALID_UUID7_FILE}/a%2fb)`,
        check: (el) => {
          expect(el.querySelector("a")).toBeNull();
          expect(() => canonicalBridgeFilesUrl(`media://${VALID_UUID7_FILE}/a%2fb`)).toThrow();
        },
      },
      {
        name: "23. valid media://<uuidv7>.mp4 renders <mk-media> in promoted <div> (no <p><div> nesting)",
        md: `![clip](${VALID_MEDIA_MP4})`,
        check: (el) => {
          expect(parseFileReference(VALID_MEDIA_MP4)).toBeDefined();
          expect(el.querySelector("p mk-media")).toBeNull();
          expect(el.querySelector("p div")).toBeNull();
          const mediaEl = el.querySelector("div > mk-media") as MkMediaElement | null;
          expect(mediaEl).not.toBeNull();
          expect(mediaEl?.src).toBe(VALID_MEDIA_MP4);
        },
      },
      {
        name: "24. > 64 KiB markdown degrades cleanly to plain <pre> text",
        md: `# Heading <script>alert(1)</script>\n${"a".repeat(65_600)}`,
        check: (el) => {
          expect(el.querySelector("h1")).toBeNull();
          expect(el.querySelector("script")).toBeNull();
          const pre = el.querySelector("pre");
          expect(pre).not.toBeNull();
          expect(pre?.style.whiteSpace).toBe("pre-wrap");
          expect(pre?.textContent?.length).toBeGreaterThan(65_536);
        },
      },
      {
        name: "25. mailto header injection rejected while valid mailto admitted",
        md: "[bad](mailto:a@b.com%0d%0aBcc:evil@x.com) [good](mailto:alice@example.com)",
        check: (el) => {
          const links = [...el.querySelectorAll("a")];
          expect(links).toHaveLength(1);
          expect(links[0].getAttribute("href")).toBe("mailto:alice@example.com");
        },
      },
      {
        name: "26. offscreen textarea RCDATA breakout attempt cannot inject script",
        md: "</textarea><script>alert(1)</script>&amp;",
        check: (el) => {
          expect(el.querySelector("script")).toBeNull();
          expect(el.querySelector("textarea")).toBeNull();
          expect(el.textContent).toContain("</textarea><script>alert(1)</script>");
        },
      },
      {
        name: "27. doc-mode remote image rejects fragment and credentialed URLs identically to externalHref",
        md: "![f](https://example.com/a.png#frag) ![c](https://u:p@example.com/a.png) ![ok](https://example.com/a.png)",
        check: (el) => {
          expect(externalHref("https://example.com/a.png#frag")).toBeUndefined();
          expect(externalHref("https://u:p@example.com/a.png")).toBeUndefined();
          expect(externalHref("https://example.com/a.png")).toBe("https://example.com/a.png");
          const imgs = [...el.querySelectorAll("img")];
          expect(imgs).toHaveLength(1);
          expect(imgs[0].getAttribute("src")).toBe("https://example.com/a.png");
          expect(imgs[0].getAttribute("referrerpolicy")).toBe("no-referrer");
        },
      },
      {
        name: "28. literal CR/LF and entity CR/LF inside mailto: URI rejected without header injection",
        md: "[crlf-ent](mailto:a@b.com&#13;&#10;bcc=x)",
        check: (el) => {
          expect(el.querySelector("a")).toBeNull();
          expect(resolveMarkdownLink("mailto:a@b.com\r\nbcc=x")).toBeUndefined();
          const rawEl = document.createElement("mk-markdown") as MkMarkdownElement;
          rawEl.content = "[crlf](<mailto:a@b.com\r\nbcc=x>)";
          document.body.append(rawEl);
          for (const a of rawEl.querySelectorAll("a")) {
            const href = a.getAttribute("href") ?? "";
            expect(href).not.toMatch(/[\r\n]|%0[da]|bcc/i);
          }
          rawEl.remove();
        },
      },
      {
        name: "29. nested bracket javascript: Markdown link rejected",
        md: "[[click](javascript:alert(1))]",
        check: (el) => {
          expect(el.querySelector("a")).toBeNull();
          expect(el.textContent).toContain("click");
        },
      },
    ];

    expect(vectors.length).toBeGreaterThanOrEqual(20);

    for (const v of vectors) {
      const el = document.createElement("mk-markdown") as MkMarkdownElement;
      el.content = v.md;
      document.body.append(el);
      assertClosedElementSet(el);
      v.check(el);
      el.remove();
    }
  });

  it("enforces L-008 parity between <mk-markdown> admission and consumer validators across HTTP(S) and media://", () => {
    const httpCandidates = [
      "https://example.com/ok",
      "http://127.0.0.1:8080/page#section",
      "https://user:pass@example.com/nope",
      "https://example.com/has space",
      "https://example.com/has\nnewline",
      "https://example.com/has\ttab",
      "https://",
      "http://",
    ];
    for (const candidate of httpCandidates) {
      const encoded = candidate.replaceAll("\n", "&#10;").replaceAll("\t", "&#9;");
      const md = document.createElement("mk-markdown") as MkMarkdownElement;
      md.content = `[x](<${encoded}>)`;
      document.body.append(md);
      const a = md.querySelector("a");
      const consumerAccepted = externalNavigationHref(candidate) !== undefined;
      expect(resolveMarkdownLink(candidate) !== undefined, `resolveMarkdownLink parity for ${JSON.stringify(candidate)}`).toBe(consumerAccepted);
      expect(a !== null, `HTTP parity mismatch for ${JSON.stringify(candidate)}`).toBe(consumerAccepted);
      if (a) {
        expect(externalNavigationHref(a.getAttribute("href") ?? undefined)).toBe(a.getAttribute("href"));
      }
      md.remove();
    }

    const mediaCandidates = [
      VALID_MEDIA_DOC,
      VALID_MEDIA_PNG,
      "media://123",
      "media://../etc/passwd",
      `media://${VALID_UUID7_FILE}/%2e%2e`,
      `media://${VALID_UUID7_FILE}/a%2fb`,
      "file_not_a_uuidv7",
    ];
    for (const ref of mediaCandidates) {
      const md = document.createElement("mk-markdown") as MkMarkdownElement;
      md.content = `[doc](${ref})`;
      document.body.append(md);
      const a = md.querySelector("a");
      let consumerAccepted = false;
      try {
        canonicalBridgeFilesUrl(ref);
        consumerAccepted = true;
      } catch {
        consumerAccepted = false;
      }
      expect(a !== null, `media parity mismatch for ${JSON.stringify(ref)}`).toBe(consumerAccepted);
      md.remove();
    }
  });

  it("rejects invalid <mk-media>, <mk-avatar>, and openLightbox refs with 0 files.url calls on non-media schemes and 0 files.save calls overall", () => {
    const nonMediaInvalid = [
      "javascript:alert(1)",
      "data:image/png;base64,iVBORw0KGgo=",
      "blob:https://example.com/123",
      "file:///etc/passwd",
      "mygo://localhost/api/v1/me",
      "https://user:pass@example.com/a.png",
      "https://example.com/a.png#frag",
    ];
    for (const bad of nonMediaInvalid) {
      const media = document.createElement("mk-media") as MkMediaElement;
      media.src = bad;
      media.kind = "image";
      document.body.append(media);
      expect(media.shadowRoot?.querySelector("img")).toBeNull();
      expect(media.shadowRoot?.querySelector('[part="unavailable"]')).not.toBeNull();
      media.openPreview();
      media.remove();

      const fileMedia = document.createElement("mk-media") as MkMediaElement;
      fileMedia.src = bad;
      fileMedia.kind = "file";
      document.body.append(fileMedia);
      expect(fileMedia.shadowRoot?.querySelector("a")).toBeNull();
      (fileMedia.shadowRoot?.querySelector('[part="file-card"]') as HTMLElement | null)?.click();
      fileMedia.remove();

      const avatar = document.createElement("mk-avatar") as MkAvatarElement;
      avatar.src = bad;
      avatar.name = "Alice";
      document.body.append(avatar);
      expect(avatar.shadowRoot?.querySelector("img")).toBeNull();
      avatar.remove();

      window.morningKit.openLightbox({ src: bad, kind: "image" });
    }
    expect(bridgeHandles.filesUrl).toHaveBeenCalledTimes(0);
    expect(bridgeHandles.filesSave).toHaveBeenCalledTimes(0);
    expect(document.querySelector('[data-mk-overlay-host="lightbox"]')).toBeNull();

    const invalidMediaRefs = [
      "media://123",
      "media://../etc/passwd",
      `media://${VALID_UUID7_FILE}/%2e%2e`,
      `media://${VALID_UUID7_FILE}/a%2fb`,
      "file_invalid",
    ];
    for (const badRef of invalidMediaRefs) {
      const media = document.createElement("mk-media") as MkMediaElement;
      media.src = badRef;
      media.kind = "file";
      document.body.append(media);
      expect(media.shadowRoot?.querySelector("a")).toBeNull();
      (media.shadowRoot?.querySelector('[part="file-card"]') as HTMLElement | null)?.click();
      media.remove();

      const avatar = document.createElement("mk-avatar") as MkAvatarElement;
      avatar.src = badRef;
      avatar.name = "Bob";
      document.body.append(avatar);
      expect(avatar.shadowRoot?.querySelector("img")).toBeNull();
      avatar.remove();

      window.morningKit.openLightbox({ src: badRef, kind: "image" });
    }
    expect(bridgeHandles.filesSave).toHaveBeenCalledTimes(0);
    expect(document.querySelector('[data-mk-overlay-host="lightbox"]')).toBeNull();
  });

  it("treats media:// and file_ references as unavailable with 0 errors when window.morning is absent", () => {
    removeMockBridge();

    const md = document.createElement("mk-markdown") as MkMarkdownElement;
    md.content = `[doc](${VALID_MEDIA_DOC}) ![pic](${VALID_MEDIA_PNG})`;
    document.body.append(md);
    expect(md.querySelector("a")).toBeNull();
    expect(md.querySelector("mk-media")).toBeNull();

    const media = document.createElement("mk-media") as MkMediaElement;
    media.src = VALID_MEDIA_PNG;
    media.kind = "image";
    document.body.append(media);
    expect(media.shadowRoot?.querySelector("img")).toBeNull();
    expect(media.shadowRoot?.querySelector('[part="unavailable"]')).not.toBeNull();

    const avatar = document.createElement("mk-avatar") as MkAvatarElement;
    avatar.src = VALID_MEDIA_PNG;
    avatar.name = "No Bridge";
    document.body.append(avatar);
    expect(avatar.shadowRoot?.querySelector("img")).toBeNull();
  });

  it("omits invalid poster attribute on lightbox <video> while still playing valid video src", () => {
    const origShowModal = HTMLDialogElement.prototype.showModal;
    const origMatches = HTMLDialogElement.prototype.matches;
    HTMLDialogElement.prototype.showModal = function () {
      this.setAttribute("open", "");
    };
    HTMLDialogElement.prototype.matches = (function (this: HTMLDialogElement, sel: string): boolean {
      if (sel === ":modal") return this.hasAttribute("open");
      return origMatches.call(this, sel);
    }) as Element["matches"];
    try {
      window.morningKit.openLightbox({
        src: "https://example.com/v.mp4",
        kind: "video",
        poster: "javascript:alert(1)",
      });
      const host = document.querySelector('[data-mk-overlay-host="lightbox"]');
      const video = host?.shadowRoot?.querySelector("video") as HTMLVideoElement | null;
      expect(video).not.toBeNull();
      expect(video?.getAttribute("src")).toBe("https://example.com/v.mp4");
      expect(video?.getAttribute("poster")).toBeNull();
      expect(video?.poster).toBe("");
    } finally {
      HTMLDialogElement.prototype.showModal = origShowModal;
      HTMLDialogElement.prototype.matches = origMatches;
    }
  });

  it("forbids transform, filter, and contain properties on .mk-dialog rules across kit CSS", () => {
    const here = dirname(fileURLToPath(import.meta.url));
    const stylesDir = resolve(here, "styles");
    const styleFiles = readdirSync(stylesDir)
      .filter((name) => name.endsWith(".css"))
      .sort()
      .map((name) => resolve(stylesDir, name));
    const builtKitCss = resolve(here, "../../../internal/base/pluginview/kit.css");
    const forbiddenProps = new Set(["transform", "filter", "contain"]);

    function collectDialogRules(cssText: string): Array<{ selector: string; properties: string[] }> {
      const text = cssText.replace(/\/\*[\s\S]*?\*\//g, "");
      const out: Array<{ selector: string; properties: string[] }> = [];
      function walk(from: number): number {
        let i = from;
        let start = from;
        while (i < text.length) {
          const ch = text[i];
          if (ch === "}") return i + 1;
          if (ch === ";") {
            start = ++i;
            continue;
          }
          if (ch !== "{") {
            i++;
            continue;
          }
          const prelude = text.slice(start, i).trim();
          if (prelude.startsWith("@")) {
            i = walk(i + 1);
          } else {
            let depth = 1;
            const bodyStart = i + 1;
            i++;
            while (i < text.length && depth > 0) {
              if (text[i] === "{") depth++;
              else if (text[i] === "}") depth--;
              i++;
            }
            const body = text.slice(bodyStart, i - 1);
            if (/\.mk-dialog\b/.test(prelude)) {
              const properties = body
                .split(";")
                .map((decl) => decl.trim())
                .filter(Boolean)
                .map((decl) => decl.slice(0, decl.indexOf(":")).trim().toLowerCase())
                .filter(Boolean);
              out.push({ selector: prelude, properties });
            }
          }
          start = i;
        }
        return i;
      }
      walk(0);
      return out;
    }

    let styleDialogRuleCount = 0;
    let builtDialogRuleCount = 0;
    const violations: string[] = [];

    for (const file of [...styleFiles, builtKitCss]) {
      const rules = collectDialogRules(readFileSync(file, "utf8"));
      if (file === builtKitCss) builtDialogRuleCount += rules.length;
      else styleDialogRuleCount += rules.length;
      for (const rule of rules) {
        for (const prop of rule.properties) {
          if (forbiddenProps.has(prop)) {
            violations.push(`${file}: ${rule.selector} declares ${prop}`);
          }
        }
      }
    }

    expect(styleDialogRuleCount).toBeGreaterThan(0);
    expect(builtDialogRuleCount).toBeGreaterThan(0);
    expect(violations).toEqual([]);
  });
});
