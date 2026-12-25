import { Lexer, type Token, type Tokens } from "marked";
import { externalHref } from "../../lib/url-policy";
import { emit, getAttr, getMorningBridge, h, on, putAttr, setStrAttr } from "../core/dom";
import { decodeHtmlEntities } from "../core/entities";
import { kitLabels } from "../core/labels";
import { watchHostLocale } from "../core/time";
import { isMediaReferenceCandidate, resolveMarkdownLink, resolveMediaUrl } from "../core/url";

const MAX_MARKDOWN_LENGTH = 65_536;
const HEADING_TAGS = ["h1", "h2", "h3", "h4", "h5", "h6"] as const;
const VALID_ALIGNS = new Set(["left", "center", "right"]);
const INLINE_WRAP = { strong: "strong", em: "em", del: "del" } as const;

const normalizeMode = (raw: string | null): MkMarkdownMode => (raw === "im" ? "im" : "doc");

function simpleImPrefix(tokens: readonly Token[]): string | undefined {
  if (tokens.length !== 1 || tokens[0].type !== "text") return undefined;
  const tok = tokens[0] as Tokens.Text;
  if (tok.tokens?.length) return undefined;
  const parts = decodeHtmlEntities(tok.text).split("|");
  return parts.length === 2 && parts[0].trim().length > 0 && parts[0].length <= 8 ? `${parts[0]}：${parts[1]}` : undefined;
}

function hasInlineMedia(nodes: readonly (Node | string)[]): boolean {
  for (const node of nodes) {
    if (node instanceof Element) {
      const tag = node.tagName.toLowerCase();
      if (tag === "mk-media" || tag === "div" || node.querySelector("mk-media,div") !== null) return true;
    }
  }
  return false;
}

/** Autonomous Light DOM Markdown renderer using marked.Lexer AST-to-DOM construction and L-008 URL validation. */
export class MkMarkdownElementImpl extends HTMLElement implements MkMarkdownElement {
  static readonly observedAttributes = ["content", "mode", "default-media-kind"] as const;

  #content: string | undefined;
  #mediaItems: readonly MkMediaItem[] | undefined;
  #unsubContext: (() => void) | undefined;
  #loadState: MkMediaLoadState = "idle";
  #imgStates = new WeakMap<HTMLImageElement, MkMediaLoadState>();

  connectedCallback(): void {
    let initial = true;
    this.#unsubContext = watchHostLocale(() => {
      if (!initial) this.#render();
    });
    initial = false;
    this.#render();
  }

  disconnectedCallback(): void {
    this.#unsubContext?.();
    this.#unsubContext = undefined;
  }

  attributeChangedCallback(name: string, oldValue: string | null, newValue: string | null): void {
    if (oldValue === newValue) return;
    if (name === "content") this.#content = newValue ?? "";
    if (this.isConnected) this.#render();
  }

  get content(): string { return this.#content ?? getAttr(this, "content") ?? ""; }
  set content(value: string) {
    const next = typeof value === "string" ? value : "";
    if (next === this.content && this.#content !== undefined) return;
    this.#content = next;
    if (this.isConnected) this.#render();
  }

  get mode(): MkMarkdownMode { return normalizeMode(getAttr(this, "mode")); }
  set mode(value: MkMarkdownMode) { setStrAttr(this, "mode", normalizeMode(value)); }

  get defaultMediaKind(): string { return getAttr(this, "default-media-kind") ?? ""; }
  set defaultMediaKind(value: string) { setStrAttr(this, "default-media-kind", typeof value === "string" ? value.trim() : ""); }

  get mediaItems(): readonly MkMediaItem[] | undefined { return this.#mediaItems; }
  set mediaItems(value: readonly MkMediaItem[] | undefined) {
    this.#mediaItems = Array.isArray(value) ? value : undefined;
    if (this.isConnected) this.#render();
  }

  get loadState(): MkMediaLoadState { return this.#loadState; }

  #syncLoadState(): void {
    const mediaEls = Array.from(this.querySelectorAll<MkMediaElement>("mk-media"));
    const imgEls = Array.from(this.querySelectorAll<HTMLImageElement>("img"));
    let next: MkMediaLoadState = "loaded";
    if (mediaEls.length === 0 && imgEls.length === 0) {
      next = this.content ? "loaded" : "idle";
    } else {
      let hasLoading = false;
      let hasError = false;
      for (const el of mediaEls) {
        if (el.loadState === "loading") hasLoading = true;
        else if (el.loadState === "error") hasError = true;
      }
      for (const img of imgEls) {
        const st = this.#imgStates.get(img) ?? (img.complete && img.naturalWidth > 0 ? "loaded" : "loading");
        if (st === "loading") hasLoading = true;
        else if (st === "error") hasError = true;
      }
      next = hasLoading ? "loading" : hasError ? "error" : "loaded";
    }
    if (this.#loadState === next) return;
    this.#loadState = next;
    putAttr(this, "data-load-state", next);
    if (this.isConnected) {
      emit<MkMediaLoadStateDetail>(this, "mk-load-state", { loadState: next, src: "", kind: "image" });
    }
  }

  #render(): void {
    const src = this.content;
    if (!src) {
      this.replaceChildren();
      this.#syncLoadState();
      return;
    }
    if (src.length > MAX_MARKDOWN_LENGTH) {
      const pre = h("pre", { "data-mk-plain": "1" }, src);
      pre.style.whiteSpace = "pre-wrap";
      this.replaceChildren(pre);
      this.#syncLoadState();
      return;
    }
    const mode = this.mode;
    this.replaceChildren(...this.#mapTokens(Lexer.lex(src, { gfm: true, breaks: mode === "im" }), mode, true));
    this.#syncLoadState();
  }

  #mapTokens(tokens: readonly Token[], mode: MkMarkdownMode, block: boolean): Array<Node | string> {
    const out: Array<Node | string> = [];
    for (const token of tokens) {
      const rendered = block ? this.#block(token, mode) : this.#inline(token, mode);
      if (Array.isArray(rendered)) out.push(...rendered);
      else if (rendered !== null) out.push(rendered);
    }
    return out;
  }

  #block(token: Token, mode: MkMarkdownMode): Node | string | Array<Node | string> | null {
    switch (token.type) {
      case "space":
      case "def":
        return null;
      case "paragraph": {
        const children = this.#mapTokens((token as Tokens.Paragraph).tokens ?? [], mode, false);
        return children.length ? h(hasInlineMedia(children) ? "div" : "p", undefined, ...children) : null;
      }
      case "heading": {
        const tok = token as Tokens.Heading;
        return h(HEADING_TAGS[Math.max(0, Math.min(5, (tok.depth || 1) - 1))], undefined, ...this.#mapTokens(tok.tokens ?? [], mode, false));
      }
      case "blockquote":
        return h("blockquote", undefined, ...this.#mapTokens((token as Tokens.Blockquote).tokens ?? [], mode, true));
      case "code":
        return h("pre", undefined, h("code", undefined, (token as Tokens.Code).text ?? ""));
      case "hr":
        return h("hr");
      case "list": {
        const list = token as Tokens.List;
        const attrs = list.ordered && typeof list.start === "number" && list.start !== 1 ? { start: String(list.start) } : undefined;
        return h(list.ordered ? "ol" : "ul", attrs, ...list.items.map((item) => h("li", undefined, ...this.#mapTokens(item.tokens ?? [], mode, true))));
      }
      case "table": {
        const tbl = token as Tokens.Table;
        const cell = (tag: "th" | "td", c: Tokens.TableCell, i: number): HTMLTableCellElement => {
          const el = h(tag, undefined, ...this.#mapTokens(c.tokens ?? [], mode, false));
          const align = tbl.align[i];
          if (align && VALID_ALIGNS.has(align)) el.style.textAlign = align;
          return el;
        };
        return h(
          "table",
          undefined,
          h("thead", undefined, h("tr", undefined, ...tbl.header.map((c, i) => cell("th", c, i)))),
          tbl.rows.length ? h("tbody", undefined, ...tbl.rows.map((r) => h("tr", undefined, ...r.map((c, i) => cell("td", c, i))))) : null,
        );
      }
      case "html":
        return token.raw;
      default:
        return this.#inline(token, mode);
    }
  }

  #inline(token: Token, mode: MkMarkdownMode): Node | string | Array<Node | string> | null {
    if (token.type in INLINE_WRAP) {
      return h(
        INLINE_WRAP[token.type as keyof typeof INLINE_WRAP],
        undefined,
        ...this.#mapTokens((token as Tokens.Strong).tokens ?? [], mode, false),
      );
    }
    switch (token.type) {
      case "text": {
        const tok = token as Tokens.Text;
        return tok.tokens?.length ? this.#mapTokens(tok.tokens, mode, false) : decodeHtmlEntities(tok.text ?? "");
      }
      case "escape":
        return (token as Tokens.Escape).text ?? "";
      case "br":
        return h("br");
      case "codespan":
        return h("code", undefined, (token as Tokens.Codespan).text ?? "");
      case "checkbox": {
        const input = h("input", { type: "checkbox" });
        input.disabled = true;
        input.checked = Boolean((token as Tokens.Checkbox).checked);
        return input;
      }
      case "html":
        return token.raw;
      case "link":
        return this.#link(token as Tokens.Link, mode);
      case "image":
        return this.#image(token as Tokens.Image, mode);
      default:
        return token.raw || null;
    }
  }

  #link(token: Tokens.Link, mode: MkMarkdownMode): Node {
    const decodedHref = token.autolink ? token.href : decodeHtmlEntities(token.href ?? "");
    const title = token.title ? decodeHtmlEntities(token.title) : "";
    const resolved = resolveMarkdownLink(decodedHref);
    const prefixed = mode === "im" ? simpleImPrefix(token.tokens ?? []) : undefined;
    const children: Array<Node | string> =
      prefixed !== undefined
        ? [prefixed]
        : token.tokens?.length
          ? this.#mapTokens(token.tokens, mode, false)
          : [decodeHtmlEntities(token.text ?? "")];
    if (!resolved) return h("span", undefined, ...children);
    return this.#interactiveLink(resolved.kind, resolved.href, resolved.kind === "media" ? resolved.resolvedUrl : resolved.href, title, children);
  }

  #image(token: Tokens.Image, mode: MkMarkdownMode): Node | null {
    const decodedHref = decodeHtmlEntities(token.href ?? "");
    const alt = decodeHtmlEntities(token.text ?? "");
    const title = token.title ? decodeHtmlEntities(token.title) : "";
    const list = this.#mediaItems ?? [];
    const fallbackLabel = `[${alt || kitLabels.image()}]`;

    if (isMediaReferenceCandidate(decodedHref)) {
      if (list.some((item) => item.type === "video" && item.thumbnail === decodedHref)) return null;
      return resolveMediaUrl(decodedHref) ? this.#inlineMedia(decodedHref, alt, list) : h("span", undefined, fallbackLabel);
    }
    const validExt = externalHref(decodedHref);
    if (!validExt) return h("span", undefined, fallbackLabel);
    if (mode === "im") {
      return list.some((item) => item.url === validExt)
        ? this.#inlineMedia(validExt, alt, list)
        : this.#interactiveLink("external", validExt, validExt, title, [fallbackLabel]);
    }
    const img = h("img", { alt, title: title || undefined, referrerpolicy: "no-referrer", loading: "lazy" });
    this.#imgStates.set(img, "loading");
    on(img, "load", () => {
      this.#imgStates.set(img, "loaded");
      this.#syncLoadState();
    });
    on(img, "error", () => {
      this.#imgStates.set(img, "error");
      this.#syncLoadState();
    });
    on(img, "click", () => {
      emit<MkMediaClickDetail>(this, "mk-media-click", { src: validExt, kind: "image", alt }, true);
    });
    img.src = validExt;
    if (img.complete && img.naturalWidth > 0) this.#imgStates.set(img, "loaded");
    return img;
  }

  #inlineMedia(url: string, alt: string, list: readonly MkMediaItem[]): HTMLElement {
    const el = document.createElement("mk-media") as MkMediaElement;
    const known = list.find((item) => item.url === url);
    el.media = known
      ? { ...known, name: known.name || alt || undefined }
      : { url, type: this.defaultMediaKind || undefined, name: alt || undefined };
    on(el, "mk-load-state", () => this.#syncLoadState());
    return el;
  }

  #interactiveLink(
    kind: MkLinkClickDetail["kind"],
    canonicalHref: string,
    domHref: string,
    title: string,
    children: readonly (Node | string)[],
  ): HTMLAnchorElement {
    const a = h(
      "a",
      kind === "mailto"
        ? { title: title || undefined }
        : { target: "_blank", rel: "noopener noreferrer", referrerpolicy: "no-referrer", title: title || undefined },
      ...children,
    );
    a.href = domHref;
    on(a, "click", ((clickEvent: MouseEvent) => {
      const text = a.textContent ?? "";
      if (emit<MkLinkClickDetail>(this, "mk-link-click", { href: canonicalHref, text, kind }, true).defaultPrevented) {
        clickEvent.preventDefault();
        return;
      }
      const bridge = getMorningBridge();
      if (kind === "external") {
        if (bridge && typeof bridge.openExternal === "function") {
          clickEvent.preventDefault();
          void bridge.openExternal(canonicalHref).catch(() => {});
        }
        return;
      }
      if (kind === "media") {
        clickEvent.preventDefault();
        if (bridge?.files && typeof bridge.files.save === "function") {
          void bridge.files.save({ ref: canonicalHref, name: text.trim() || kitLabels.attachment() }).catch(() => {
            bridge.ui?.toast?.({ kind: "error", message: kitLabels.saveFailed() }).catch(() => {});
          });
        }
      }
    }) as EventListener);
    return a;
  }
}
