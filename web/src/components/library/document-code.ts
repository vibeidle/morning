import { $prose } from "@milkdown/kit/utils";
import type { Node as ProseNode } from "@milkdown/kit/prose/model";
import { Plugin } from "@milkdown/kit/prose/state";
import { Decoration, DecorationSet } from "@milkdown/kit/prose/view";
import hljs from "highlight.js/lib/core";
import bash from "highlight.js/lib/languages/bash";
import css from "highlight.js/lib/languages/css";
import go from "highlight.js/lib/languages/go";
import javascript from "highlight.js/lib/languages/javascript";
import json from "highlight.js/lib/languages/json";
import python from "highlight.js/lib/languages/python";
import sql from "highlight.js/lib/languages/sql";
import typescript from "highlight.js/lib/languages/typescript";
import xml from "highlight.js/lib/languages/xml";
import yaml from "highlight.js/lib/languages/yaml";

const grammars = new Map(Object.entries({ bash, css, go, javascript, json, python, sql, typescript, xml, yaml }));
const aliases = new Map(Object.entries({
  ts: "typescript",
  tsx: "typescript",
  js: "javascript",
  jsx: "javascript",
  sh: "bash",
  shell: "bash",
  zsh: "bash",
  py: "python",
  html: "xml",
  svg: "xml",
  yml: "yaml",
}));
const highlighter = hljs.newInstance();
for (const [language, grammar] of grammars) highlighter.registerLanguage(language, grammar);

export const CODE_LANGUAGE_OPTIONS: ReadonlyArray<{ value: string; label: string }> = [
  { value: "", label: "" },
  { value: "go", label: "Go" },
  { value: "typescript", label: "TypeScript" },
  { value: "javascript", label: "JavaScript" },
  { value: "json", label: "JSON" },
  { value: "sql", label: "SQL" },
  { value: "python", label: "Python" },
  { value: "bash", label: "Bash" },
  { value: "yaml", label: "YAML" },
  { value: "css", label: "CSS" },
  { value: "xml", label: "HTML / XML" },
];

const displayLabels = new Map<string, string>([
  ["go", "Go"],
  ["ts", "TypeScript"],
  ["tsx", "TypeScript"],
  ["typescript", "TypeScript"],
  ["js", "JavaScript"],
  ["jsx", "JavaScript"],
  ["javascript", "JavaScript"],
  ["json", "JSON"],
  ["sql", "SQL"],
  ["py", "Python"],
  ["python", "Python"],
  ["sh", "Bash"],
  ["shell", "Bash"],
  ["bash", "Bash"],
  ["yml", "YAML"],
  ["yaml", "YAML"],
  ["css", "CSS"],
  ["html", "HTML"],
  ["xml", "XML"],
]);

export function codeLanguageLabel(language: string | undefined, fallback: string): string {
  const trimmed = (language ?? "").trim();
  if (!trimmed) return fallback;
  return displayLabels.get(trimmed.toLowerCase()) ?? trimmed;
}

function syntaxClass(element: Element | null) {
  if (!element) return;
  if (element.matches(".hljs-keyword, .hljs-name, .hljs-literal")) return "document-code-keyword";
  if (element.matches(".hljs-type, .hljs-built_in, .hljs-title.class_")) return "document-code-type";
  if (element.matches(".hljs-string")) return "document-code-string";
  if (element.matches(".hljs-comment")) return "document-code-comment";
}

export type HighlightToken = { from: number; to: number; className: string };

export function highlightCodeText(text: string, rawLanguage: string): HighlightToken[] {
  const label = rawLanguage.trim().toLowerCase();
  const language = aliases.get(label) ?? label;
  if (!grammars.has(language) || !text || text.includes("\r")) return [];
  if (typeof document === "undefined") return [];
  const template = document.createElement("template");
  template.innerHTML = highlighter.highlight(text, { language }).value;
  if (template.content.textContent !== text) return [];
  const tokens: HighlightToken[] = [];
  const walker = document.createTreeWalker(template.content, NodeFilter.SHOW_TEXT);
  let offset = 0;
  for (let textNode = walker.nextNode(); textNode; textNode = walker.nextNode()) {
    const end = offset + (textNode.textContent?.length ?? 0);
    let parent = textNode.parentElement;
    let className: string | undefined;
    while (parent && !className) {
      className = syntaxClass(parent);
      parent = parent.parentElement;
    }
    if (className && end > offset) {
      const last = tokens.at(-1);
      if (last?.className === className && last.to === offset) last.to = end;
      else tokens.push({ from: offset, to: end, className });
    }
    offset = end;
  }
  return tokens;
}

export const documentCodeColors = $prose(() => {
  const cache = new WeakMap<ProseNode, HighlightToken[]>();
  const decorate = (doc: ProseNode) => {
    const decorations: Decoration[] = [];
    doc.descendants((node, position) => {
      if (node.type.name !== "code_block") return;
      let tokens = cache.get(node);
      if (!tokens) {
        tokens = highlightCodeText(node.textContent, String(node.attrs.language ?? ""));
        cache.set(node, tokens);
      }
      if (tokens.length) decorations.push(Decoration.node(position, position + node.nodeSize, { class: "document-code-highlighted" }));
      for (const { from, to, className } of tokens) decorations.push(Decoration.inline(position + 1 + from, position + 1 + to, { class: className }));
      return false;
    });
    return DecorationSet.create(doc, decorations);
  };
  const plugin: Plugin<DecorationSet> = new Plugin({
    state: {
      init: (_config, state) => decorate(state.doc),
      apply: (change, previous) => change.docChanged ? decorate(change.doc) : previous,
    },
    props: { decorations: state => plugin.getState(state) },
  });
  return plugin;
});
