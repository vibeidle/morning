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
