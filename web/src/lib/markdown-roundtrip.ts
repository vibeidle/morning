import { remark } from "remark";
import remarkGfm from "remark-gfm";

export const documentMarkdownOptions = {
  bullet: "-",
  rule: "-",
  emphasis: "*",
  strong: "*",
  fence: "`",
  listItemIndent: "one",
} as const;
const processor = remark().use(remarkGfm).data("settings", documentMarkdownOptions);

function withoutPositions(value: unknown): unknown {
  if (Array.isArray(value)) return value.map(withoutPositions);
  if (!value || typeof value !== "object") return value;
  return Object.fromEntries(Object.keys(value).filter(key => key !== "position").sort().map(key => [key, withoutPositions((value as Record<string, unknown>)[key])]));
}

function hasUnsupportedNode(node: { type: string; value?: string; children?: readonly unknown[] }): boolean {
  return (node.type === "text" && /\$\$|\$(?!\s|\$)[^$\n]*[^$\s]\$|^:{2,3}[\w-]+|(?:^|\s):[\w-]+[\[{]/m.test(node.value ?? "")) ||
    !!node.children?.some(child => hasUnsupportedNode(child as Parameters<typeof hasUnsupportedNode>[0]));
}

export type DocumentHeading = {
  id: string;
  level: 1 | 2 | 3;
  text: string;
};

type MarkdownAstNode = {
  type: string;
  depth?: number;
  value?: string;
  children?: readonly MarkdownAstNode[];
};

const ESCAPED_CALLOUT_LINE_RE = /^( {0,3}>[ \t]*(?:>[ \t]*)*)\\\[!(NOTE|TIP|IMPORTANT|WARNING|CAUTION)\](?=\s|$)/i;
const FENCE_OPEN_RE = /^(?: {0,3}>[ \t]*)* {0,3}(`{3,}|~{3,})/;

export function unescapeGitHubCallouts(markdown: string): string {
  const lines = markdown.split("\n");
  let fenceChar = "";
  let fenceLen = 0;
  let changed = false;
  const out = lines.map((rawLine) => {
    const hasCR = rawLine.endsWith("\r");
    const line = hasCR ? rawLine.slice(0, -1) : rawLine;
    if (fenceChar) {
      const stripped = line.replace(/^(?: {0,3}>[ \t]*)*/, "");
      const closeMatch = /^ {0,3}(`{3,}|~{3,})[ \t]*$/.exec(stripped);
      if (closeMatch && closeMatch[1][0] === fenceChar && closeMatch[1].length >= fenceLen) {
        fenceChar = "";
        fenceLen = 0;
      }
      return rawLine;
    }
    const openMatch = FENCE_OPEN_RE.exec(line);
    if (openMatch) {
      const marker = openMatch[1];
      const rest = line.slice(openMatch[0].length);
      if (marker[0] === "~" || !rest.includes("`")) {
        fenceChar = marker[0];
        fenceLen = marker.length;
        return rawLine;
      }
    }
    const replaced = line.replace(ESCAPED_CALLOUT_LINE_RE, "$1[!$2]");
    if (replaced !== line) {
      changed = true;
      return hasCR ? `${replaced}\r` : replaced;
    }
    return rawLine;
  });
  return changed ? out.join("\n") : markdown;
}

function headingPlainText(node: MarkdownAstNode): string {
  if (typeof node.value === "string") return node.value;
  if (!node.children?.length) return "";
  return node.children.map(headingPlainText).join("");
}

export function extractDocumentHeadings(markdown: string): DocumentHeading[] {
  const headings: DocumentHeading[] = [];
  let index = 0;
  const walk = (node: MarkdownAstNode) => {
    if (node.type === "heading") {
      const depth = Number(node.depth ?? 0);
      if (depth >= 1 && depth <= 3) {
        const text = headingPlainText(node).trim();
        const id = `doc-h-${index++}`;
        if (text) {
          headings.push({ id, level: depth as 1 | 2 | 3, text });
        }
      }
      return;
    }
    if (!node.children?.length) return;
    for (const child of node.children) walk(child);
  };
  try {
    walk(processor.parse(markdown) as unknown as MarkdownAstNode);
  } catch {
    return [];
  }
  return headings;
}

export function markdownRoundTrips(source: string, serialize = (text: string) => processor.stringify(processor.parse(text))): boolean {
  if (/^\uFEFF?---[ \t]*\r?\n(?:[^\n]*\n)*?(?:---|\.\.\.)[ \t]*(?:\r?\n|$)/.test(source)) return false;
  try {
    const ast = processor.parse(source);
    if (hasUnsupportedNode(ast)) return false;
    const serialized = serialize(source);
    return JSON.stringify(withoutPositions(ast)) === JSON.stringify(withoutPositions(processor.parse(serialized)));
  } catch {
    return false;
  }
}
