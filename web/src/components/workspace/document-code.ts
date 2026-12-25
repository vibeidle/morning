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
const aliases = new Map(Object.entries({ ts: "typescript", js: "javascript", sh: "bash", py: "python", html: "xml", yml: "yaml" }));
const highlighter = hljs.newInstance();
for (const [language, grammar] of grammars) highlighter.registerLanguage(language, grammar);

function syntaxClass(element: Element | null) {
  if (!element) return;
  if (element.matches(".hljs-keyword, .hljs-name, .hljs-literal")) return "document-code-keyword";
  if (element.matches(".hljs-type, .hljs-built_in, .hljs-title.class_")) return "document-code-type";
  if (element.matches(".hljs-string")) return "document-code-string";
  if (element.matches(".hljs-comment")) return "document-code-comment";
}

type Highlight = { from: number; to: number; className: string };

function highlights(node: ProseNode): Highlight[] {
  const label = String(node.attrs.language).toLowerCase();
  const language = aliases.get(label) ?? label;
  if (!grammars.has(language) || !node.textContent) return [];
  const text = node.textContent;
  if (text.includes("\r")) return [];
  const template = document.createElement("template");
  template.innerHTML = highlighter.highlight(text, { language }).value;
  if (template.content.textContent !== text) return [];
  const tokens: Highlight[] = [];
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
  const cache = new WeakMap<ProseNode, Highlight[]>();
  const decorate = (doc: ProseNode) => {
    const decorations: Decoration[] = [];
    doc.descendants((node, position) => {
      if (node.type.name !== "code_block") return;
      let tokens = cache.get(node);
      if (!tokens) {
        tokens = highlights(node);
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
