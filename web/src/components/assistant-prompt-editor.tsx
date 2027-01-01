import { baseKeymap, splitBlock } from "@milkdown/kit/prose/commands";
import { closeHistory, history, redo, undo } from "@milkdown/kit/prose/history";
import { keymap } from "@milkdown/kit/prose/keymap";
import {
  Fragment,
  Schema,
  Slice,
  type Node as ProseMirrorNode,
} from "@milkdown/kit/prose/model";
import { EditorState, NodeSelection, TextSelection, type Transaction } from "@milkdown/kit/prose/state";
import { EditorView, type NodeView } from "@milkdown/kit/prose/view";
import {
  forwardRef,
  useEffect,
  useImperativeHandle,
  useRef,
  type ClipboardEvent,
  type DragEvent,
} from "react";
import { avatarSrc } from "@/components/source-avatar";
import { resolveBotAvatar } from "@/lib/bot-avatar";
import { buildMascotSvgElement } from "@/lib/bot-avatar-shapes";
import {
  decodeLibraryMentionPath,
  formatPromptPlainText,
  parsePromptSegments,
  type PromptMentionAttrs,
  type PromptMentionKind,
  type PromptMentionMetadata,
  type PromptMentionMetadataLookup,
  type PromptSegment,
  type ProseAutocompleteTrigger,
} from "@/lib/prompt-mentions";
import { avatarPalette, cn, hueOf, initials } from "@/lib/utils";

export {
  decodeLibraryMentionPath,
  formatPromptPlainText,
  parsePromptSegments,
  type PromptMentionAttrs,
  type PromptMentionKind,
  type PromptMentionMetadata,
  type PromptMentionMetadataLookup,
  type PromptSegment,
  type ProseAutocompleteTrigger,
};

export type PromptCaretCoords = {
  top: number;
  bottom: number;
  left: number;
};

export type AssistantPromptEditorHandle = {
  focus: () => void;
  getTrigger: () => ProseAutocompleteTrigger | null;
  getTriggerCoords: (pos: number) => PromptCaretCoords | null;
  getSelection: () => { from: number; to: number };
  setSelection: (from: number, to?: number) => void;
  setText: (text: string) => void;
  replaceRangeWithMention: (pmFrom: number, pmTo: number, attrs: PromptMentionAttrs) => void;
  replaceRangeWithText: (pmFrom: number, pmTo: number, text: string) => void;
  getClipboardText: () => string;
  getEditorDOM: () => HTMLElement | null;
};

export type AssistantPromptEditorProps = {
  id?: string;
  value: string;
  onChange: (value: string) => void;
  onTriggerChange?: (trigger: ProseAutocompleteTrigger | null, meta?: { fromPaste?: boolean }) => void;
  onKeyDown?: (event: globalThis.KeyboardEvent) => boolean;
  onCompositionStart?: (event: globalThis.CompositionEvent) => void;
  onCompositionEnd?: (event: globalThis.CompositionEvent) => void;
  onFocus?: () => void;
  onBlur?: () => void;
  onPaste?: (event: ClipboardEvent<HTMLElement>) => void;
  onDragOver?: (event: DragEvent<HTMLElement>) => void;
  onDragLeave?: () => void;
  onDrop?: (event: DragEvent<HTMLElement>) => void;
  disabled?: boolean;
  autoFocus?: boolean;
  allowEnterNewline?: boolean;
  placeholder: string;
  ariaLabel: string;
  ariaControls?: string;
  ariaActiveDescendant?: string;
  ariaDescribedBy?: string;
  ariaInvalid?: boolean;
  metadataLookup?: PromptMentionMetadataLookup;
  className?: string;
};

export const promptEditorSchema = new Schema({
  nodes: {
    doc: {
      content: "paragraph+",
    },
    paragraph: {
      content: "inline*",
      toDOM: () => ["p", 0],
      parseDOM: [{ tag: "p" }],
    },
    text: {
      group: "inline",
    },
    hard_break: {
      inline: true,
      group: "inline",
      selectable: false,
      toDOM: () => ["br"],
      parseDOM: [{ tag: "br" }],
    },
    mention: {
      inline: true,
      group: "inline",
      atom: true,
      selectable: true,
      attrs: {
        token: { default: "" },
        label: { default: "" },
        uri: { default: "" },
        kind: { default: "contact" },
        avatarURL: { default: "" },
        channelID: { default: "" },
        sourceID: { default: "" },
      },
      toDOM: (node) => [
        "span",
        {
          "data-mention-pill": "",
          "data-mention-kind": String(node.attrs.kind ?? ""),
          "data-mention-uri": String(node.attrs.uri ?? ""),
          "data-mention-token": String(node.attrs.token ?? ""),
          contenteditable: "false",
        },
        String(node.attrs.label ?? ""),
      ],
      parseDOM: [
        {
          tag: "span[data-mention-token]",
          getAttrs: (dom) => {
            if (!(dom instanceof HTMLElement)) return false;
            const token = dom.getAttribute("data-mention-token") ?? "";
            if (!token) return false;
            const parsed = parsePromptSegments(token);
            if (parsed.length === 1 && parsed[0].type === "mention") {
              return parsed[0].attrs;
            }
            return false;
          },
        },
      ],
    },
  },
  marks: {},
});

/** parsePromptText parses canonical prompt Markdown into a ProseMirror document with inline mention atoms. */
export function parsePromptText(
  text: string,
  metadataLookup?: PromptMentionMetadataLookup,
): ProseMirrorNode {
  const normalized = text.replace(/\r\n?/g, "\n");
  const lines = normalized.split("\n");
  const paragraphs = lines.map((line) => {
    const segments = parsePromptSegments(line, metadataLookup);
    const children: ProseMirrorNode[] = [];
    for (const seg of segments) {
      if (seg.type === "text") {
        if (seg.text) children.push(promptEditorSchema.text(seg.text));
      } else {
        children.push(promptEditorSchema.nodes.mention.create(seg.attrs));
      }
    }
    return promptEditorSchema.nodes.paragraph.create(null, children);
  });
  return promptEditorSchema.nodes.doc.create(null, paragraphs);
}

function serializeInlineContainer(node: ProseMirrorNode): string {
  let out = "";
  for (let i = 0; i < node.childCount; i += 1) {
    const child = node.child(i);
    if (child.isText) out += child.text ?? "";
    else if (child.type.name === "mention") out += String(child.attrs.token ?? "");
    else if (child.type.name === "hard_break") out += "\n";
  }
  return out;
}

/** serializePromptDoc serializes a ProseMirror prompt document back to canonical Markdown losslessly. */
export function serializePromptDoc(doc: ProseMirrorNode): string {
  const lines: string[] = [];
  for (let i = 0; i < doc.childCount; i += 1) {
    lines.push(serializeInlineContainer(doc.child(i)));
  }
  return lines.join("\n");
}

function serializeFragment(fragment: Fragment): string {
  const parts: string[] = [];
  let hasBlocks = false;
  for (let i = 0; i < fragment.childCount; i += 1) {
    if (fragment.child(i).isBlock) {
      hasBlocks = true;
      break;
    }
  }
  if (!hasBlocks) {
    let out = "";
    for (let i = 0; i < fragment.childCount; i += 1) {
      const child = fragment.child(i);
      if (child.isText) out += child.text ?? "";
      else if (child.type.name === "mention") out += String(child.attrs.token ?? "");
      else if (child.type.name === "hard_break") out += "\n";
    }
    return out;
  }
  for (let i = 0; i < fragment.childCount; i += 1) {
    const child = fragment.child(i);
    if (child.isBlock) parts.push(serializeInlineContainer(child));
    else if (child.isText) parts.push(child.text ?? "");
    else if (child.type.name === "mention") parts.push(String(child.attrs.token ?? ""));
  }
  return parts.join("\n");
}

export function serializePromptSlice(slice: Slice): string {
  return serializeFragment(slice.content);
}

function isDocEmpty(doc: ProseMirrorNode): boolean {
  if (doc.childCount !== 1) return false;
  return doc.firstChild?.childCount === 0;
}

/**
 * detectProseAutocompleteTrigger inspects the plain-text run immediately before the caret
 * inside the active paragraph without crossing mention pills or block boundaries.
 */
export function detectProseAutocompleteTrigger(state: EditorState): ProseAutocompleteTrigger | null {
  const { selection } = state;
  if (!selection.empty) return null;
  const { $from } = selection;
  if (!$from.parent.isTextblock) return null;

  const parentOffset = $from.parentOffset;
  let runText = "";
  let precededByNonText = false;
  let precededByHardBreak = false;

  let offset = 0;
  for (let i = 0; i < $from.parent.childCount; i += 1) {
    const child = $from.parent.child(i);
    const childEnd = offset + child.nodeSize;
    if (offset >= parentOffset) break;

    if (child.isText) {
      const sliceEnd = Math.min(parentOffset, childEnd) - offset;
      runText += (child.text ?? "").slice(0, sliceEnd);
    } else {
      runText = "";
      precededByNonText = true;
      precededByHardBreak = child.type.name === "hard_break";
    }
    offset = childEnd;
  }

  const allowStartOfRun = !precededByNonText || precededByHardBreak;
  const atPattern = allowStartOfRun ? /(?:^|\s)@([^\s@]*)$/ : /\s@([^\s@]*)$/;
  const atMatch = atPattern.exec(runText);
  if (atMatch) {
    const query = atMatch[1];
    const pmTo = $from.pos;
    const pmFrom = pmTo - query.length - 1;
    return { trigger: "@", start: pmFrom, end: pmTo, pmFrom, pmTo, query };
  }

  const slashPattern = allowStartOfRun ? /(?:^|\s)\/([^\s/]*)$/ : /\s\/([^\s/]*)$/;
  const slashMatch = slashPattern.exec(runText);
  if (slashMatch) {
    const query = slashMatch[1];
    const pmTo = $from.pos;
    const pmFrom = pmTo - query.length - 1;
    return { trigger: "/", start: pmFrom, end: pmTo, pmFrom, pmTo, query };
  }

  return null;
}

const SVG_NS = "http://www.w3.org/2000/svg";

function createLucideIconSVG(kind: Exclude<PromptMentionKind, "bot" | "contact" | "group">): SVGSVGElement {
  const svg = document.createElementNS(SVG_NS, "svg");
  svg.setAttribute("viewBox", "0 0 24 24");
  svg.setAttribute("fill", "none");
  svg.setAttribute("stroke", "currentColor");
  svg.setAttribute("stroke-width", "1.75");
  svg.setAttribute("stroke-linecap", "round");
  svg.setAttribute("stroke-linejoin", "round");
  svg.setAttribute("aria-hidden", "true");
  svg.setAttribute("class", "lucide size-[13px] shrink-0 text-muted-foreground");

  const addEl = (tag: string, attrs: Record<string, string>) => {
    const el = document.createElementNS(SVG_NS, tag);
    for (const [k, v] of Object.entries(attrs)) el.setAttribute(k, v);
    svg.appendChild(el);
  };

  if (kind === "directory") {
    addEl("path", {
      d: "M20 20a2 2 0 0 0 2-2V8a2 2 0 0 0-2-2h-7.9a2 2 0 0 1-1.69-.9L9.6 3.9A2 2 0 0 0 7.93 3H4a2 2 0 0 0-2 2v13a2 2 0 0 0 2 2Z",
    });
  } else if (kind === "table") {
    addEl("path", { d: "M9 3H5a2 2 0 0 0-2 2v4m6-6h10a2 2 0 0 1 2 2v4M9 3v18m0 0h10a2 2 0 0 0 2-2V9M9 21H5a2 2 0 0 1-2-2V9m0 0h18" });
  } else if (kind === "dashboard") {
    addEl("rect", { width: "7", height: "9", x: "3", y: "3", rx: "1" });
    addEl("rect", { width: "7", height: "5", x: "14", y: "3", rx: "1" });
    addEl("rect", { width: "7", height: "9", x: "14", y: "12", rx: "1" });
    addEl("rect", { width: "7", height: "5", x: "3", y: "16", rx: "1" });
  } else if (kind === "plugin") {
    addEl("path", {
      d: "M15.39 4.39a1 1 0 0 0 1.68-.474 2.5 2.5 0 1 1 3.014 3.015 1 1 0 0 0-.474 1.68l1.683 1.682a2.414 2.414 0 0 1 0 3.414L19.61 15.39a1 1 0 0 1-1.68-.474 2.5 2.5 0 1 0-3.014 3.015 1 1 0 0 1 .474 1.68l-1.683 1.682a2.414 2.414 0 0 1-3.414 0L8.61 19.61a1 1 0 0 0-1.68.474 2.5 2.5 0 1 1-3.014-3.015 1 1 0 0 0 .474-1.68l-1.683-1.682a2.414 2.414 0 0 1 0-3.414L4.39 8.61a1 1 0 0 1 1.68.474 2.5 2.5 0 1 0 3.014-3.015 1 1 0 0 1-.474-1.68l1.683-1.682a2.414 2.414 0 0 1 3.414 0Z",
    });
  } else {
    addEl("path", { d: "M15 2H6a2 2 0 0 0-2 2v16a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V7Z" });
    addEl("path", { d: "M14 2v4a2 2 0 0 0 2 2h4" });
    addEl("path", { d: "M10 9H8" });
    addEl("path", { d: "M16 13H8" });
    addEl("path", { d: "M16 17H8" });
  }

  return svg;
}

function friendlyMentionTitle(attrs: PromptMentionAttrs): string {
  if (attrs.kind === "bot" || attrs.kind === "plugin") {
    return attrs.label;
  }
  if (attrs.kind === "contact" || attrs.kind === "group") {
    return attrs.channelID ? `${attrs.label} · ${attrs.channelID}` : attrs.label;
  }
  return decodeLibraryMentionPath(attrs.uri) ?? attrs.label;
}

class MentionNodeView implements NodeView {
  dom: HTMLSpanElement;

  constructor(node: ProseMirrorNode) {
    this.dom = document.createElement("span");
    this.render(node);
  }

  private render(node: ProseMirrorNode) {
    const attrs = node.attrs as PromptMentionAttrs;
    const kind = attrs.kind || "contact";
    const label = attrs.label || "";
    const uri = attrs.uri || "";
    const token = attrs.token || "";

    this.dom.textContent = "";
    this.dom.setAttribute("data-mention-pill", "");
    this.dom.setAttribute("data-mention-kind", kind);
    this.dom.setAttribute("data-mention-uri", uri);
    this.dom.setAttribute("data-mention-token", token);
    this.dom.setAttribute("contenteditable", "false");
    this.dom.setAttribute("title", friendlyMentionTitle(attrs));
    this.dom.className =
      "mx-0.5 inline-flex items-center gap-1 rounded-full border border-border/80 bg-muted/70 px-1.5 py-0.5 text-xs font-medium leading-4 text-foreground align-baseline select-none";

    if (kind === "contact" || kind === "group") {
      const avatar = document.createElement("span");
      avatar.setAttribute("data-mention-avatar", "");
      avatar.setAttribute("aria-hidden", "true");
      const hue = hueOf(uri || label);
      const light = avatarPalette(hue, false);
      const dark = avatarPalette(hue, true);
      avatar.className =
        "relative inline-flex size-4 shrink-0 items-center justify-center overflow-hidden rounded-full bg-[var(--avatar-bg-light)] text-[9px] font-semibold leading-none text-[var(--avatar-fg-light)] select-none dark:bg-[var(--avatar-bg-dark)] dark:text-[var(--avatar-fg-dark)]";
      avatar.style.setProperty("--avatar-bg-light", light.bg);
      avatar.style.setProperty("--avatar-fg-light", light.fg);
      avatar.style.setProperty("--avatar-bg-dark", dark.bg);
      avatar.style.setProperty("--avatar-fg-dark", dark.fg);
      avatar.textContent = initials(label);

      const resolvedSrc = avatarSrc(attrs.avatarURL || undefined);
      if (resolvedSrc) {
        const img = document.createElement("img");
        img.src = resolvedSrc;
        img.alt = "";
        img.referrerPolicy = "no-referrer";
        img.className = "absolute inset-0 size-full object-cover";
        img.addEventListener("error", () => {
          img.remove();
        });
        avatar.appendChild(img);
      }
      this.dom.appendChild(avatar);
    } else if (kind === "bot") {
      const resolved = resolveBotAvatar({
        id: attrs.sourceID || undefined,
        avatar: attrs.avatarURL || undefined,
        name: label,
      });
      const preset = resolved.kind === "preset" ? resolved.preset : resolved.fallback;
      const avatar = document.createElement("span");
      avatar.setAttribute("data-mention-avatar", "");
      avatar.setAttribute("data-bot-avatar", label || attrs.sourceID || "");
      avatar.setAttribute("data-bot-avatar-preset", `${preset.mascot}/${preset.color}`);
      avatar.setAttribute("data-bot-avatar-detail", "hide");
      avatar.setAttribute("aria-hidden", "true");
      avatar.className = "inline-flex size-4 shrink-0 select-none items-center justify-center overflow-hidden rounded-[4px]";
      const mountPresetSvg = () => {
        avatar.setAttribute("data-bot-avatar-bg", preset.color);
        avatar.appendChild(buildMascotSvgElement(preset.mascot));
      };
      if (resolved.kind === "image") {
        const img = document.createElement("img");
        img.src = resolved.src;
        img.alt = "";
        img.referrerPolicy = "no-referrer";
        img.className = "size-full object-cover";
        img.addEventListener("error", () => {
          img.remove();
          mountPresetSvg();
        });
        avatar.appendChild(img);
      } else {
        mountPresetSvg();
      }
      this.dom.appendChild(avatar);
    } else {
      this.dom.appendChild(createLucideIconSVG(kind));
    }

    const labelEl = document.createElement("span");
    labelEl.setAttribute("data-mention-label", "");
    labelEl.className = "max-w-[160px] truncate";
    labelEl.textContent = label;
    this.dom.appendChild(labelEl);
  }

  update(node: ProseMirrorNode): boolean {
    if (node.type.name !== "mention") return false;
    this.render(node);
    return true;
  }

  stopEvent(): boolean {
    return false;
  }

  ignoreMutation(): boolean {
    return true;
  }
}

function isMentionPill(node: ProseMirrorNode | null | undefined): node is ProseMirrorNode {
  return Boolean(node && node.type.name === "mention" && node.isAtom);
}

function safeScrollIntoView(tr: Transaction): Transaction {
  if (typeof Range !== "undefined" && typeof Range.prototype.getClientRects === "function") {
    return tr.scrollIntoView();
  }
  return tr;
}

const promptBaseKeymap = Object.fromEntries(
  Object.entries(baseKeymap).filter(([key]) => key !== "Enter"),
);

function createPillKeyHandler(
  key: "Backspace" | "Delete" | "ArrowLeft" | "ArrowRight",
  isIMEBlocked: () => boolean,
) {
  return (state: EditorState, dispatch?: (tr: Transaction) => void, view?: EditorView): boolean => {
    if (view?.composing || isIMEBlocked()) return false;
    const { selection } = state;

    if (selection instanceof NodeSelection && isMentionPill(selection.node)) {
      if (key === "Backspace" || key === "Delete") {
        if (dispatch) {
          dispatch(safeScrollIntoView(state.tr.deleteSelection()));
        }
        return true;
      }
      if (key === "ArrowLeft" || key === "ArrowRight") {
        if (dispatch) {
          const targetPos = key === "ArrowLeft" ? selection.from : selection.to;
          dispatch(safeScrollIntoView(state.tr.setSelection(TextSelection.create(state.doc, targetPos))));
        }
        return true;
      }
    }

    if (!selection.empty) return false;
    const side = key === "Backspace" || key === "ArrowLeft" ? "before" : "after";
    const pill = side === "before" ? selection.$from.nodeBefore : selection.$from.nodeAfter;
    if (!isMentionPill(pill)) return false;

    const at = selection.from;
    const [from, to] = side === "before" ? [at - pill.nodeSize, at] : [at, at + pill.nodeSize];
    if (dispatch) {
      if (key === "Backspace" || key === "Delete") {
        dispatch(safeScrollIntoView(state.tr.delete(from, to)));
      } else {
        const caret = side === "before" ? from : to;
        dispatch(safeScrollIntoView(state.tr.setSelection(TextSelection.create(state.doc, caret))));
      }
    }
    return true;
  };
}

function buildEditorAttributes(props: {
  id?: string;
  ariaLabel: string;
  placeholder: string;
  ariaControls?: string;
  ariaActiveDescendant?: string;
  ariaDescribedBy?: string;
  ariaInvalid?: boolean;
  disabled: boolean;
  empty: boolean;
  className?: string;
}): Record<string, string> {
  const attrs: Record<string, string> = {
    "data-composer-input": "",
    "data-placeholder": props.placeholder,
    "data-empty": props.empty ? "true" : "false",
    role: "textbox",
    "aria-multiline": "true",
    "aria-label": props.ariaLabel,
    "aria-autocomplete": "list",
    spellcheck: "true",
    class: cn(
      "block h-auto w-full border-0 bg-transparent px-3 pt-2.5 pb-1.5 text-sm leading-6 text-foreground [box-shadow:none] outline-none min-h-[3.25rem] max-h-[15rem] overflow-y-auto whitespace-pre-wrap break-words focus:border-0 focus:outline-none focus-visible:outline-none",
      props.disabled && "cursor-not-allowed opacity-50",
      props.className,
    ),
  };
  if (props.id) attrs.id = props.id;
  if (props.disabled) attrs["aria-disabled"] = "true";
  if (props.ariaControls) attrs["aria-controls"] = props.ariaControls;
  if (props.ariaActiveDescendant) attrs["aria-activedescendant"] = props.ariaActiveDescendant;
  if (props.ariaDescribedBy) attrs["aria-describedby"] = props.ariaDescribedBy;
  if (props.ariaInvalid) attrs["aria-invalid"] = "true";
  return attrs;
}

export const AssistantPromptEditor = forwardRef<AssistantPromptEditorHandle, AssistantPromptEditorProps>(
  function AssistantPromptEditor(
    {
      id,
      value,
      onChange,
      onTriggerChange,
      onKeyDown,
      onCompositionStart,
      onCompositionEnd,
      onFocus,
      onBlur,
      onPaste,
      onDragOver,
      onDragLeave,
      onDrop,
      disabled = false,
      autoFocus = false,
      allowEnterNewline = false,
      placeholder,
      ariaLabel,
      ariaControls,
      ariaActiveDescendant,
      ariaDescribedBy,
      ariaInvalid,
      metadataLookup,
      className,
    },
    ref,
  ) {
    const mountRef = useRef<HTMLDivElement>(null);
    const viewRef = useRef<EditorView | null>(null);
    const autoFocusRef = useRef(autoFocus);
    autoFocusRef.current = autoFocus;
    const allowEnterNewlineRef = useRef(allowEnterNewline);
    allowEnterNewlineRef.current = allowEnterNewline;
    const latestValueRef = useRef(value);
    latestValueRef.current = value;
    const lastEmittedValueRef = useRef(value);
    const isComposingRef = useRef(false);
    const lastKeyIsIMERef = useRef(false);
    const pendingExternalValueRef = useRef<string | null>(null);
    const composeReconcileGenRef = useRef(0);
    const fromPasteRef = useRef(false);

    const callbacksRef = useRef({
      onChange,
      onTriggerChange,
      onKeyDown,
      onCompositionStart,
      onCompositionEnd,
      onFocus,
      onBlur,
      onPaste,
      onDragOver,
      onDragLeave,
      onDrop,
      metadataLookup,
    });
    callbacksRef.current = {
      onChange,
      onTriggerChange,
      onKeyDown,
      onCompositionStart,
      onCompositionEnd,
      onFocus,
      onBlur,
      onPaste,
      onDragOver,
      onDragLeave,
      onDrop,
      metadataLookup,
    };

    const attrsPropsRef = useRef({
      id,
      ariaLabel,
      placeholder,
      ariaControls,
      ariaActiveDescendant,
      ariaDescribedBy,
      ariaInvalid,
      disabled,
      className,
    });
    attrsPropsRef.current = {
      id,
      ariaLabel,
      placeholder,
      ariaControls,
      ariaActiveDescendant,
      ariaDescribedBy,
      ariaInvalid,
      disabled,
      className,
    };

    function syncDOMAttributes(view: EditorView) {
      const next = buildEditorAttributes({
        ...attrsPropsRef.current,
        empty: isDocEmpty(view.state.doc),
      });
      view.setProps({
        editable: () => !attrsPropsRef.current.disabled,
        attributes: next,
      });
    }

    function applyExternalValue(view: EditorView, nextValue: string) {
      const parsed = parsePromptText(nextValue, callbacksRef.current.metadataLookup);
      const tr = view.state.tr
        .replaceWith(0, view.state.doc.content.size, parsed.content)
        .setMeta("addToHistory", false)
        .setMeta("externalSync", true);
      const endSelection = TextSelection.atEnd(tr.doc);
      tr.setSelection(endSelection);
      lastEmittedValueRef.current = nextValue;
      view.dispatch(tr);
    }

    useEffect(() => {
      const host = mountRef.current;
      if (!host) return;

      const initialDoc = parsePromptText(value, callbacksRef.current.metadataLookup);
      lastEmittedValueRef.current = value;

      const isIMEBlocked = () => isComposingRef.current || lastKeyIsIMERef.current;

      const state = EditorState.create({
        doc: initialDoc,
        plugins: [
          history(),
          keymap({
            Backspace: createPillKeyHandler("Backspace", isIMEBlocked),
            Delete: createPillKeyHandler("Delete", isIMEBlocked),
            ArrowLeft: createPillKeyHandler("ArrowLeft", isIMEBlocked),
            ArrowRight: createPillKeyHandler("ArrowRight", isIMEBlocked),
            Enter: (editorState, dispatch, editorView) => {
              if (!allowEnterNewlineRef.current || editorView?.composing || isIMEBlocked()) return false;
              return splitBlock(editorState, dispatch, editorView);
            },
            "Shift-Enter": (editorState, dispatch, editorView) => {
              if (editorView?.composing || isIMEBlocked()) return false;
              return splitBlock(editorState, dispatch, editorView);
            },
            "Mod-z": undo,
            "Meta-z": undo,
            "Ctrl-z": undo,
            "Shift-Mod-z": redo,
            "Shift-Meta-z": redo,
            "Shift-Ctrl-z": redo,
            "Mod-y": redo,
            "Ctrl-y": redo,
          }),
          keymap(promptBaseKeymap),
        ],
      });

      const view = new EditorView(host, {
        state,
        editable: () => !attrsPropsRef.current.disabled,
        attributes: buildEditorAttributes({
          ...attrsPropsRef.current,
          empty: isDocEmpty(initialDoc),
        }),
        nodeViews: {
          mention: (node) => new MentionNodeView(node),
        },
        handleScrollToSelection: () =>
          typeof Range === "undefined" || typeof Range.prototype.getClientRects !== "function",
        clipboardTextSerializer: (slice) => serializePromptSlice(slice),
        handleKeyDown: (editorView, event) => {
          lastKeyIsIMERef.current = Boolean(
            event.isComposing || event.keyCode === 229 || editorView.composing || isComposingRef.current,
          );
          return callbacksRef.current.onKeyDown?.(event) ?? false;
        },
        handlePaste: (editorView, event) => {
          if (attrsPropsRef.current.disabled) return true;
          const files = event.clipboardData?.files;
          if (files && files.length > 0 && callbacksRef.current.onPaste) {
            callbacksRef.current.onPaste(event as unknown as ClipboardEvent<HTMLElement>);
            if (event.defaultPrevented) return true;
            return true;
          }
          const plain = event.clipboardData?.getData("text/plain");
          if (plain == null || plain === "") {
            return false;
          }
          event.preventDefault();
          fromPasteRef.current = true;
          const parsed = parsePromptText(plain, callbacksRef.current.metadataLookup);
          const tr = safeScrollIntoView(
            editorView.state.tr
              .replaceSelection(new Slice(parsed.content, 1, 1))
              .setMeta("uiEvent", "paste"),
          );
          editorView.dispatch(tr);
          fromPasteRef.current = false;
          return true;
        },
        handleDOMEvents: {
          focus: () => {
            callbacksRef.current.onFocus?.();
            return false;
          },
          blur: () => {
            callbacksRef.current.onBlur?.();
            return false;
          },
          compositionstart: (editorView, event) => {
            composeReconcileGenRef.current += 1;
            isComposingRef.current = true;
            editorView.dom.setAttribute("data-empty", "false");
            callbacksRef.current.onCompositionStart?.(event as globalThis.CompositionEvent);
            return false;
          },
          compositionend: (editorView, event) => {
            isComposingRef.current = false;
            callbacksRef.current.onCompositionEnd?.(event as globalThis.CompositionEvent);
            const gen = ++composeReconcileGenRef.current;
            const schedule = (fn: () => void) => {
              if (typeof queueMicrotask === "function") queueMicrotask(fn);
              else void Promise.resolve().then(fn);
            };
            schedule(() => {
              schedule(() => {
                if (composeReconcileGenRef.current !== gen) return;
                const currentView = viewRef.current;
                if (!currentView || currentView !== editorView) return;
                if (currentView.composing || isComposingRef.current) return;
                const deferred = pendingExternalValueRef.current;
                pendingExternalValueRef.current = null;
                const currentDoc = serializePromptDoc(currentView.state.doc);
                if (
                  deferred !== null &&
                  deferred === latestValueRef.current &&
                  deferred !== currentDoc &&
                  deferred !== lastEmittedValueRef.current
                ) {
                  applyExternalValue(currentView, deferred);
                } else {
                  currentView.dom.setAttribute("data-empty", isDocEmpty(currentView.state.doc) ? "true" : "false");
                  callbacksRef.current.onTriggerChange?.(detectProseAutocompleteTrigger(currentView.state), {
                    fromPaste: false,
                  });
                }
              });
            });
            return false;
          },
          dragover: (_view, event) => {
            callbacksRef.current.onDragOver?.(event as unknown as DragEvent<HTMLElement>);
            return false;
          },
          dragleave: () => {
            callbacksRef.current.onDragLeave?.();
            return false;
          },
          drop: (_view, event) => {
            if (event.dataTransfer?.types?.includes("Files")) {
              callbacksRef.current.onDrop?.(event as unknown as DragEvent<HTMLElement>);
              return true;
            }
            return false;
          },
        },
        dispatchTransaction(transaction) {
          const nextState = view.state.apply(transaction);
          view.updateState(nextState);

          const emptyAttr = isDocEmpty(nextState.doc) ? "true" : "false";
          if (view.dom.getAttribute("data-empty") !== emptyAttr) {
            view.dom.setAttribute("data-empty", emptyAttr);
          }

          const isExternal = Boolean(transaction.getMeta("externalSync"));
          const fromPaste = fromPasteRef.current || transaction.getMeta("uiEvent") === "paste";

          if (transaction.docChanged) {
            const serialized = serializePromptDoc(nextState.doc);
            if (!isExternal && serialized !== lastEmittedValueRef.current) {
              pendingExternalValueRef.current = null;
              lastEmittedValueRef.current = serialized;
              callbacksRef.current.onChange(serialized);
            }
          }

          if ((transaction.docChanged || transaction.selectionSet) && !isComposingRef.current && !view.composing) {
            callbacksRef.current.onTriggerChange?.(detectProseAutocompleteTrigger(nextState), { fromPaste });
          }
        },
      });

      viewRef.current = view;
      if (autoFocusRef.current && !attrsPropsRef.current.disabled) {
        view.focus();
      }
      return () => {
        composeReconcileGenRef.current += 1;
        viewRef.current = null;
        view.destroy();
      };
    }, []);

    useEffect(() => {
      const view = viewRef.current;
      if (!view) return;
      syncDOMAttributes(view);
    }, [id, ariaLabel, placeholder, ariaControls, ariaActiveDescendant, ariaDescribedBy, ariaInvalid, disabled, className]);

    useEffect(() => {
      const view = viewRef.current;
      if (!view) return;
      const currentDoc = serializePromptDoc(view.state.doc);
      if (value === lastEmittedValueRef.current || value === currentDoc) {
        lastEmittedValueRef.current = value;
        pendingExternalValueRef.current = null;
        return;
      }
      if (view.composing || isComposingRef.current) {
        pendingExternalValueRef.current = value;
        return;
      }
      pendingExternalValueRef.current = null;
      applyExternalValue(view, value);
    }, [value]);

    useImperativeHandle(
      ref,
      () => ({
        focus: () => {
          viewRef.current?.focus();
        },
        getTrigger: () => {
          const view = viewRef.current;
          return view ? detectProseAutocompleteTrigger(view.state) : null;
        },
        getTriggerCoords: (pos: number) => {
          const view = viewRef.current;
          if (!view) return null;
          const clamped = Math.max(0, Math.min(pos, view.state.doc.content.size));
          try {
            const coords = view.coordsAtPos(clamped);
            if (
              !Number.isFinite(coords.top) ||
              !Number.isFinite(coords.bottom) ||
              !Number.isFinite(coords.left) ||
              coords.bottom <= coords.top
            ) {
              return null;
            }
            return { top: coords.top, bottom: coords.bottom, left: coords.left };
          } catch {
            return null;
          }
        },
        getSelection: () => {
          const view = viewRef.current;
          if (!view) return { from: 0, to: 0 };
          return { from: view.state.selection.from, to: view.state.selection.to };
        },
        setSelection: (from: number, to?: number) => {
          const view = viewRef.current;
          if (!view) return;
          const clampedFrom = Math.max(0, Math.min(from, view.state.doc.content.size));
          const clampedTo = Math.max(0, Math.min(to ?? clampedFrom, view.state.doc.content.size));
          const tr = view.state.tr.setSelection(TextSelection.create(view.state.doc, clampedFrom, clampedTo));
          view.dispatch(tr);
        },
        setText: (text: string) => {
          const view = viewRef.current;
          if (!view) return;
          const parsed = parsePromptText(text, callbacksRef.current.metadataLookup);
          const tr = view.state.tr.replaceWith(0, view.state.doc.content.size, parsed.content);
          tr.setSelection(TextSelection.atEnd(tr.doc));
          view.dispatch(tr);
        },
        replaceRangeWithMention: (pmFrom: number, pmTo: number, attrs: PromptMentionAttrs) => {
          const view = viewRef.current;
          if (!view || view.composing || isComposingRef.current) return;
          const docSize = view.state.doc.content.size;
          const from = Math.max(0, Math.min(pmFrom, docSize));
          const to = Math.max(from, Math.min(pmTo, docSize));
          const nextChar = to < docSize ? view.state.doc.textBetween(to, Math.min(to + 1, docSize)) : "";
          const replaceTo = nextChar === " " ? to + 1 : to;

          view.dispatch(closeHistory(view.state.tr));
          const mentionNode = promptEditorSchema.nodes.mention.create(attrs);
          const spaceNode = promptEditorSchema.text(" ");
          const tr = safeScrollIntoView(
            view.state.tr.replaceWith(from, replaceTo, Fragment.from([mentionNode, spaceNode])),
          );
          const caretPos = from + mentionNode.nodeSize + 1;
          tr.setSelection(TextSelection.create(tr.doc, Math.min(caretPos, tr.doc.content.size)));
          view.dispatch(tr);
          view.dispatch(closeHistory(view.state.tr));
          view.focus();
        },
        replaceRangeWithText: (pmFrom: number, pmTo: number, text: string) => {
          const view = viewRef.current;
          if (!view || view.composing || isComposingRef.current) return;
          const docSize = view.state.doc.content.size;
          const from = Math.max(0, Math.min(pmFrom, docSize));
          const to = Math.max(from, Math.min(pmTo, docSize));
          const nextChar = to < docSize ? view.state.doc.textBetween(to, Math.min(to + 1, docSize)) : "";
          const replaceTo = nextChar === " " ? to + 1 : to;
          const inserted = `${text} `;

          view.dispatch(closeHistory(view.state.tr));
          const tr = safeScrollIntoView(view.state.tr.insertText(inserted, from, replaceTo));
          tr.setSelection(TextSelection.create(tr.doc, Math.min(from + inserted.length, tr.doc.content.size)));
          view.dispatch(tr);
          view.dispatch(closeHistory(view.state.tr));
          view.focus();
        },
        getClipboardText: () => {
          const view = viewRef.current;
          if (!view) return "";
          const { selection, doc } = view.state;
          if (!selection.empty) {
            return serializePromptSlice(selection.content());
          }
          return serializePromptDoc(doc);
        },
        getEditorDOM: () => viewRef.current?.dom ?? null,
      }),
      [],
    );

    return <div ref={mountRef} className="assistant-prompt-editor" />;
  },
);
