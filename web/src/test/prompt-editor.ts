import { act } from "@testing-library/react";

function setSelectionAt(node: Node, offset: number) {
  const sel = window.getSelection();
  if (!sel) return;
  const range = document.createRange();
  range.setStart(node, offset);
  range.collapse(true);
  sel.removeAllRanges();
  sel.addRange(range);
  document.dispatchEvent(new Event("selectionchange"));
}

/**
 * setPromptEditorText updates a mounted ProseMirror AssistantPromptEditor DOM node in jsdom
 * the same way a user replaces text inside contenteditable, triggering ProseMirror's MutationObserver.
 */
export async function setPromptEditorText(editor: HTMLElement, text: string) {
  await act(async () => {
    const paragraphs = Array.from(editor.querySelectorAll("p"));
    for (const extra of paragraphs.slice(1)) extra.remove();
    const p = paragraphs[0] ?? editor;
    p.textContent = text;
    if (p.firstChild) {
      setSelectionAt(p.firstChild, text.length);
    } else {
      setSelectionAt(p, 0);
    }
    await Promise.resolve();
    await Promise.resolve();
  });
}

/**
 * appendPromptEditorText appends text to the first paragraph of a mounted ProseMirror editor.
 */
export async function appendPromptEditorText(editor: HTMLElement, text: string) {
  await act(async () => {
    const p = editor.querySelector("p") ?? editor;
    const last = p.lastChild;
    if (last && last.nodeType === Node.TEXT_NODE) {
      last.textContent = `${last.textContent ?? ""}${text}`;
      setSelectionAt(last, (last.textContent ?? "").length);
    } else {
      const node = document.createTextNode(text);
      p.appendChild(node);
      setSelectionAt(node, text.length);
    }
    await Promise.resolve();
    await Promise.resolve();
  });
}
