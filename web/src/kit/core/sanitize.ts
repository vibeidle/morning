const DEFAULT_ALLOWED_TAGS = new Set<string>([
  "a", "abbr", "article", "aside", "audio", "b", "bdi", "bdo", "blockquote", "br",
  "caption", "cite", "code", "col", "colgroup", "dd", "del", "details", "dfn", "div",
  "dl", "dt", "em", "figcaption", "figure", "footer", "h1", "h2", "h3", "h4", "h5", "h6",
  "header", "hr", "i", "img", "ins", "kbd", "li", "main", "mark", "nav", "ol", "p",
  "picture", "pre", "q", "rp", "rt", "ruby", "s", "samp", "section", "small", "source",
  "span", "strong", "sub", "summary", "sup", "table", "tbody", "td", "tfoot", "th",
  "thead", "time", "tr", "u", "ul", "var", "video", "wbr",
]);

const DROP_SUBTREE_TAGS = new Set<string>([
  "script", "style", "iframe", "object", "embed", "applet", "base", "meta", "link",
  "form", "input", "textarea", "select", "button", "svg", "math", "noscript",
  "template", "portal", "frame", "frameset", "head", "title",
]);

const VOID_TAGS = new Set<string>([
  "area", "base", "br", "col", "embed", "hr", "img", "input", "link", "meta", "param", "source", "track", "wbr",
]);

const DEFAULT_ALLOWED_ATTRS = new Set<string>([
  "alt", "cite", "class", "colspan", "controls", "datetime", "dir", "height", "href",
  "id", "lang", "loading", "muted", "name", "open", "playsinline", "poster", "preload",
  "referrerpolicy", "rel", "rowspan", "scope", "src", "start", "target", "title", "type", "width",
]);

const URL_ATTRS = new Set<string>(["href", "src", "poster", "cite"]);
const SAFE_DATA_IMAGE_RE = /^data:image\/(?:png|jpeg|jpg|gif|webp|avif);base64,[a-z0-9+/=\s]+$/i;
const SAFE_URL_SCHEME_RE = /^(?:https?|mailto|tel|media):/i;
const CONTROL_OR_SPACE_RE = /[\u0000-\u0020\u007f]+/g;

function escapeText(value: string): string {
  return value.replaceAll("&", "&amp;").replaceAll("<", "&lt;").replaceAll(">", "&gt;");
}

function escapeAttr(value: string): string {
  return escapeText(value).replaceAll('"', "&quot;");
}

function isSafeSanitizedUrl(attrName: string, tagName: string, raw: string): boolean {
  const trimmed = raw.trim();
  if (!trimmed) return false;
  const compact = trimmed.replace(CONTROL_OR_SPACE_RE, "");
  if (!compact) return false;
  if (compact.startsWith("#") || (compact.startsWith("/") && !compact.startsWith("//")) || compact.startsWith("./") || compact.startsWith("../")) {
    return true;
  }
  if (SAFE_URL_SCHEME_RE.test(compact)) {
    return true;
  }
  if (tagName === "img" && attrName === "src" && SAFE_DATA_IMAGE_RE.test(trimmed)) {
    return true;
  }
  if (/^[a-z][a-z0-9+.-]*:/i.test(compact)) {
    return false;
  }
  return !compact.startsWith("//");
}

function serializeSanitizedNode(
  node: Node,
  allowedTags: ReadonlySet<string>,
  allowedAttrs: ReadonlySet<string>,
  allowDataAttrs: boolean,
): string {
  if (node.nodeType === 3) {
    return escapeText(node.nodeValue ?? "");
  }
  if (node.nodeType !== 1) {
    return "";
  }
  const el = node as Element;
  const tag = el.tagName.toLowerCase();
  if (DROP_SUBTREE_TAGS.has(tag)) {
    return "";
  }
  let inner = "";
  for (let child = el.firstChild; child; child = child.nextSibling) {
    inner += serializeSanitizedNode(child, allowedTags, allowedAttrs, allowDataAttrs);
  }
  if (!allowedTags.has(tag)) {
    return inner;
  }
  const attrs: Array<[string, string]> = [];
  let hasTargetBlank = false;
  let hasRel = false;
  for (const attr of Array.from(el.attributes)) {
    const name = attr.name.toLowerCase();
    if (name.startsWith("on") || name === "style" || name === "srcdoc" || name === "formaction" || name === "xlink:href") {
      continue;
    }
    const isDataAttr = allowDataAttrs && name.startsWith("data-") && /^data-[a-z0-9_-]+$/.test(name);
    const isAriaAttr = name.startsWith("aria-") && /^aria-[a-z0-9-]+$/.test(name);
    if (!allowedAttrs.has(name) && !isDataAttr && !isAriaAttr) {
      continue;
    }
    if (URL_ATTRS.has(name) && !isSafeSanitizedUrl(name, tag, attr.value)) {
      continue;
    }
    if (tag === "a" && name === "target" && attr.value === "_blank") {
      hasTargetBlank = true;
    }
    if (tag === "a" && name === "rel") {
      hasRel = true;
      attrs.push([name, "noopener noreferrer"]);
      continue;
    }
    attrs.push([name, attr.value]);
  }
  if (tag === "a" && hasTargetBlank && !hasRel) {
    attrs.push(["rel", "noopener noreferrer"]);
  }
  const attrStr = attrs.map(([k, v]) => ` ${k}="${escapeAttr(v)}"`).join("");
  if (VOID_TAGS.has(tag)) {
    return `<${tag}${attrStr}>`;
  }
  return `<${tag}${attrStr}>${inner}</${tag}>`;
}

/** Sanitizes untrusted HTML using an inert DOMParser document and explicit allowlist serialization. */
export function sanitizeHTML(html: string, options?: MorningKitSanitizeHTMLOptions): string {
  if (typeof html !== "string" || !html) return "";
  if (typeof DOMParser !== "function") return escapeText(html);
  const allowedTags = options?.allowedTags
    ? new Set(options.allowedTags.map((t) => String(t).toLowerCase()).filter((t) => !DROP_SUBTREE_TAGS.has(t)))
    : DEFAULT_ALLOWED_TAGS;
  const allowedAttrs = options?.allowedAttrs
    ? new Set(options.allowedAttrs.map((a) => String(a).toLowerCase()).filter((a) => !a.startsWith("on") && a !== "style" && a !== "srcdoc"))
    : DEFAULT_ALLOWED_ATTRS;
  const allowDataAttrs = options?.allowDataAttrs ?? true;

  const doc = new DOMParser().parseFromString(html, "text/html");
  if (!doc.body) return "";
  let out = "";
  for (let child = doc.body.firstChild; child; child = child.nextSibling) {
    out += serializeSanitizedNode(child, allowedTags, allowedAttrs, allowDataAttrs);
  }
  return out;
}
