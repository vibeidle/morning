import composerCSS from "../styles/shadow-composer.css?raw";
import {
  defineAttrProps,
  emit,
  getAttr,
  getMorningBridge,
  h,
  on,
  putAttr,
} from "../core/dom";
import { MkElement } from "../core/element";
import { isForceFallback } from "../core/flags";
import { kitLabels } from "../core/labels";
import {
  claimUpload,
  discardUpload,
  markComposerFocused,
  registerComposer,
  releaseUpload,
  unregisterComposer,
  type RoutedComposer,
} from "../core/router";
import { getTokenStyleSheet, lazySheet } from "../core/tokens";
import { createKitIconSvg } from "./mk-icon";

const getComposerStyleSheet = lazySheet(composerCSS);

interface InternalAttachment extends MkAttachmentState {
  blob?: Blob;
}

let attSeq = 0;

function supportsFieldSizing(): boolean {
  return (
    !isForceFallback() &&
    typeof CSS !== "undefined" &&
    typeof CSS.supports === "function" &&
    CSS.supports("field-sizing: content")
  );
}

function isImageFile(name: string, mimeType?: string): boolean {
  if (mimeType?.startsWith("image/")) return true;
  return /\.(png|jpe?g|gif|webp|avif|svg|bmp)$/i.test(name);
}

function createPreviewUrl(blob: Blob, name: string, mimeType?: string): string | undefined {
  if (!isImageFile(name, mimeType || blob.type) || typeof URL === "undefined" || typeof URL.createObjectURL !== "function") {
    return undefined;
  }
  try {
    return URL.createObjectURL(blob);
  } catch {
    return undefined;
  }
}

function revokePreviewUrl(url?: string): void {
  if (!url || typeof URL === "undefined" || typeof URL.revokeObjectURL !== "function") return;
  try {
    URL.revokeObjectURL(url);
  } catch {}
}

/** Autonomous Shadow DOM composer with delegatesFocus, P-10 IME guard, auto-grow fallback, and singleton router uploads. */
export class MkComposerElementImpl extends MkElement implements MkComposerElement, RoutedComposer {
  static readonly observedAttributes = [
    "value",
    "placeholder",
    "disabled",
    "submitting",
    "attachments",
    "accept",
    "multiple",
    "accept-draft-insert",
    "accept-drops",
    "max-rows",
    "submit-label",
    "aria-label",
  ] as const;

  declare placeholder: string;
  declare disabled: boolean;
  declare submitting: boolean;
  declare attachments: boolean;
  declare accept: string;
  declare multiple: boolean;
  declare acceptDraftInsert: boolean;
  declare maxRows: number;
  declare submitLabel: string;

  readonly #shell: HTMLDivElement;
  readonly #attStrip: HTMLDivElement;
  readonly #ta: HTMLTextAreaElement;
  readonly #attachBtn: HTMLButtonElement;
  readonly #submitBtn: HTMLButtonElement;

  #items: InternalAttachment[] = [];
  #valueDirty = false;
  #composing = false;
  #justEnded = false;
  #endedAt = 0;
  #useFieldSizing = false;
  #dragDepth = 0;
  #uploadEpoch = 0;
  #unsubCtx: (() => void) | undefined;

  constructor() {
    super();
    const shadow = this.attachKitShadow([getTokenStyleSheet(), getComposerStyleSheet()], { delegatesFocus: true });

    this.#attStrip = h("div", { class: "att", part: "attachments", hidden: "" });
    this.#ta = h("textarea", { class: "ta", part: "textarea", rows: "1" });
    this.#attachBtn = h("button", { type: "button", class: "ib", part: "attach-btn", hidden: "" }, createKitIconSvg("paperclip", 16, 1.75));
    this.#submitBtn = h("button", { type: "button", class: "ib sb", part: "submit-btn" }, createKitIconSvg("arrow-up", 16, 2));

    const toolbar = h(
      "div",
      { class: "tb", part: "toolbar" },
      h("div", { class: "tg" }, this.#attachBtn, h("slot", { name: "toolbar-start" })),
      h("div", { class: "tg" }, h("slot", { name: "toolbar-end" }), h("slot", { name: "submit" }, this.#submitBtn)),
    );

    this.#shell = h("div", { class: "sh", part: "shell" }, h("slot", { name: "header" }), this.#attStrip, this.#ta, toolbar);
    shadow.append(h("slot", { name: "notice" }), this.#shell);

    on(this.#ta, "input", () => {
      this.#valueDirty = true;
      this.#resize();
      this.#syncSubmit();
      emit<MkComposerInputDetail>(this, "mk-input", {
        value: this.#ta.value,
        selectionStart: this.#ta.selectionStart ?? this.#ta.value.length,
        selectionEnd: this.#ta.selectionEnd ?? this.#ta.value.length,
      });
    });
    on(this.#ta, "compositionstart", () => {
      this.#composing = true;
      this.#justEnded = false;
    });
    on(this.#ta, "compositionend", () => {
      this.#composing = false;
      this.#justEnded = true;
      this.#endedAt = performance.now();
    });
    on(this.#ta, "keydown", ((e: KeyboardEvent) => this.#onKeyDown(e)) as EventListener);
    on(this.#ta, "paste", ((e: ClipboardEvent) => this.#onPaste(e)) as EventListener);
    on(this.#ta, "focus", () => markComposerFocused(this));
    on(this, "focusin", () => markComposerFocused(this));
    on(this.#attachBtn, "click", () => void this.#chooseFiles());
    on(this.#submitBtn, "click", () => this.#trySubmit());
    on(this.#shell, "dragenter", ((e: DragEvent) => this.#onDragEnter(e)) as EventListener);
    on(this.#shell, "dragover", ((e: DragEvent) => this.#onDragOver(e)) as EventListener);
    on(this.#shell, "dragleave", () => this.#onDragLeave());
    on(this.#shell, "drop", ((e: DragEvent) => this.#onDrop(e)) as EventListener);
  }

  connectedCallback(): void {
    this.#useFieldSizing = supportsFieldSizing();
    this.#ta.classList.toggle("fs", this.#useFieldSizing);
    registerComposer(this);
    const bridge = getMorningBridge();
    if (bridge && typeof bridge.onContext === "function") {
      this.#unsubCtx = bridge.onContext(() => this.#sync());
    }
    this.track(() => {
      this.#uploadEpoch += 1;
      this.#unsubCtx?.();
      this.#unsubCtx = undefined;
      unregisterComposer(this);
      this.#cancelAndRevokeAll();
      this.#items = [];
      this.#renderAttachments();
    });
    this.#sync();
    this.#resize();
  }

  attributeChangedCallback(name: string, oldVal: string | null, newVal: string | null): void {
    if (oldVal === newVal) return;
    if (name === "value") {
      if (!this.#valueDirty) {
        this.#ta.value = newVal ?? "";
        this.#resize();
        this.#syncSubmit();
      }
      return;
    }
    this.#sync();
    if (name === "max-rows") this.#resize();
  }

  get value(): string {
    return this.#ta.value;
  }
  set value(v: string) {
    const next = v == null ? "" : String(v);
    this.#valueDirty = true;
    if (next === this.#ta.value) return;
    this.#ta.value = next;
    this.#resize();
    this.#syncSubmit();
  }

  get acceptDrops(): boolean {
    const raw = getAttr(this, "accept-drops");
    if (raw === null) return this.attachments;
    return raw.trim().toLowerCase() !== "false";
  }
  set acceptDrops(v: boolean) {
    putAttr(this, "accept-drops", v ? "true" : "false");
  }

  get ariaLabel(): string | null {
    return getAttr(this, "aria-label");
  }
  set ariaLabel(v: string | null) {
    putAttr(this, "aria-label", v);
    this.#sync();
  }

  get uploading(): boolean {
    return this.#items.some((item) => item.status === "uploading");
  }

  get readyFiles(): readonly MkUploadedFile[] {
    const files: MkUploadedFile[] = [];
    for (const item of this.#items) {
      if (item.status === "ready" && item.file) files.push({ ...item.file });
    }
    return files;
  }

  get canSubmit(): boolean {
    return !this.disabled && !this.submitting && !this.uploading && (this.#ta.value.trim().length > 0 || this.readyFiles.length > 0);
  }

  override focus(options?: FocusOptions): void {
    this.#ta.focus(options);
    markComposerFocused(this);
  }

  /** Clears draft text and attachments (canceling in-flight uploads and revoking preview URLs). */
  reset(): void {
    this.#uploadEpoch += 1;
    this.#valueDirty = true;
    this.#ta.value = "";
    const hadItems = this.#items.length > 0;
    this.#cancelAndRevokeAll();
    this.#items = [];
    this.#renderAttachments();
    this.#resize();
    this.#syncSubmit();
    if (hadItems) this.#emitAttachments();
  }

  /** Inserts text at the current textarea selection, leaving the caret at the end of the inserted text. */
  insertText(text: string): void {
    const chunk = String(text ?? "");
    const cur = this.#ta.value;
    const start = this.#ta.selectionStart ?? cur.length;
    const end = this.#ta.selectionEnd ?? start;
    const next = cur.slice(0, start) + chunk + cur.slice(end);
    const caret = start + chunk.length;
    this.#valueDirty = true;
    this.#ta.value = next;
    try {
      this.#ta.setSelectionRange(caret, caret);
    } catch {}
    this.#resize();
    this.#syncSubmit();
    emit<MkComposerInputDetail>(this, "mk-input", { value: next, selectionStart: caret, selectionEnd: caret });
  }

  /** Opens the file picker directly without requiring Shadow DOM traversal. */
  async openFilePicker(accept?: string): Promise<void> {
    await this.#chooseFiles(accept, true);
  }

  /** Uploads files via morning.files.upload or emits mk-files-selected when running without window.morning. */
  async addFiles(files: File[] | FileList): Promise<void> {
    if (this.disabled) return;
    const list = Array.from(files);
    if (list.length === 0) return;
    const bridge = getMorningBridge();
    if (!bridge?.files?.upload) {
      emit<MkComposerFilesSelectedDetail>(this, "mk-files-selected", { files: list });
      return;
    }
    await Promise.all(list.map((file) => this.#startBlobUpload(file, file.name, file.size, file.type || undefined)));
  }

  /** Cancels in-flight uploads, revokes preview URLs, and clears all attachments. */
  clearAttachments(): void {
    this.#uploadEpoch += 1;
    if (this.#items.length === 0) return;
    this.#cancelAndRevokeAll();
    this.#items = [];
    this.#renderAttachments();
    this.#syncSubmit();
    this.#emitAttachments();
  }

  /** Receives upload lifecycle frames dispatched by the kit core singleton router. */
  handleUploadFrame(frame: MorningViewUploadFrame): void {
    let entry = this.#items.find((it) => it.uploadID === frame.uploadID);
    if (!entry) {
      if (frame.status === "canceled") return;
      entry = {
        id: `att_${++attSeq}`,
        uploadID: frame.uploadID,
        name: frame.name || kitLabels.file(),
        size: frame.total || frame.size || 0,
        mimeType: frame.mimeType,
        status: "uploading",
        progress: 0,
      };
      this.#items.push(entry);
    }

    if (frame.status === "canceled") {
      this.#removeEntry(entry, false);
      return;
    }
    if (frame.status === "uploading") {
      entry.status = "uploading";
      entry.size = frame.total || frame.size || entry.size;
      entry.progress = frame.total > 0 ? Math.min(100, Math.round((frame.loaded / frame.total) * 100)) : 0;
    } else if (frame.status === "ready") {
      entry.status = "ready";
      entry.progress = 100;
      entry.mimeType = frame.mimeType ?? entry.mimeType;
      entry.size = frame.size ?? entry.size;
      entry.error = undefined;
      entry.file = frame.file
        ? { ...frame.file }
        : { ref: "", name: entry.name, mimeType: entry.mimeType, size: entry.size };
    } else if (frame.status === "error") {
      entry.status = "error";
      entry.error = frame.error || kitLabels.uploadFailed();
    }

    this.#renderAttachments();
    this.#syncSubmit();
    this.#emitAttachments();
  }

  #onKeyDown(e: KeyboardEvent): void {
    const composing = this.#composing || e.isComposing || e.keyCode === 229;
    const keyEv = emit<MkComposerKeyDownDetail>(
      this,
      "mk-keydown",
      {
        key: e.key,
        code: e.code,
        ctrlKey: e.ctrlKey,
        metaKey: e.metaKey,
        altKey: e.altKey,
        shiftKey: e.shiftKey,
        repeat: e.repeat,
        isComposing: composing,
        originalEvent: e,
      },
      true,
    );
    if (keyEv.defaultPrevented) {
      e.preventDefault();
      return;
    }
    if (e.key === "Escape") {
      if (!composing) {
        emit<Record<string, never>>(this, "mk-escape", {});
      }
      return;
    }
    if (e.key !== "Enter") {
      this.#justEnded = false;
      return;
    }
    if (e.shiftKey) return;
    if (composing) return;
    if (this.#justEnded) {
      this.#justEnded = false;
      if (performance.now() - this.#endedAt < 50) return;
    }
    e.preventDefault();
    this.#trySubmit();
  }

  #trySubmit(): void {
    if (!this.canSubmit) return;
    emit<MkComposerSubmitDetail>(
      this,
      "mk-submit",
      { text: this.#ta.value, files: [...this.readyFiles], reset: () => this.reset() },
      false,
    );
  }

  #onPaste(e: ClipboardEvent): void {
    if (!this.attachments || this.disabled) return;
    const files = e.clipboardData?.files;
    if (!files || files.length === 0) return;
    e.preventDefault();
    void this.addFiles(files);
  }

  #onDragEnter(e: DragEvent): void {
    if (!this.acceptDrops || this.disabled) return;
    if (!e.dataTransfer?.types?.includes("Files")) return;
    this.#dragDepth += 1;
    this.#shell.setAttribute("data-dragover", "true");
  }

  #onDragOver(e: DragEvent): void {
    if (!this.acceptDrops || this.disabled) return;
    if (!e.dataTransfer?.types?.includes("Files")) return;
    e.preventDefault();
    this.#shell.setAttribute("data-dragover", "true");
  }

  #onDragLeave(): void {
    if (this.#dragDepth > 0) this.#dragDepth -= 1;
    if (this.#dragDepth === 0) this.#shell.removeAttribute("data-dragover");
  }

  #onDrop(e: DragEvent): void {
    this.#dragDepth = 0;
    this.#shell.removeAttribute("data-dragover");
    if (!this.acceptDrops || this.disabled) return;
    const files = e.dataTransfer?.files;
    if (!files || files.length === 0) return;
    e.preventDefault();
    void this.addFiles(files);
  }

  async #chooseFiles(acceptOverride?: string, forceAllow = false): Promise<void> {
    if ((!forceAllow && !this.attachments) || this.disabled) return;
    const effectiveAccept = typeof acceptOverride === "string" && acceptOverride.trim() ? acceptOverride.trim() : this.accept || undefined;
    const bridge = getMorningBridge();
    if (bridge?.files?.choose) {
      const epoch = this.#uploadEpoch;
      try {
        const infos = await bridge.files.choose({
          accept: effectiveAccept,
          multiple: this.multiple,
        });
        const list = infos ?? [];
        if (epoch !== this.#uploadEpoch || !this.isConnected) {
          for (const info of list) {
            if (!info?.uploadID) continue;
            discardUpload(info.uploadID);
            void bridge.files.cancel(info.uploadID).catch(() => {});
          }
          return;
        }
        if (list.length === 0) return;
        for (const info of list) {
          if (!this.#items.some((it) => it.uploadID === info.uploadID)) {
            this.#items.push({
              id: `att_${++attSeq}`,
              uploadID: info.uploadID,
              name: info.name || kitLabels.file(),
              size: info.size || 0,
              mimeType: info.mimeType,
              status: "uploading",
              progress: 0,
            });
          }
          claimUpload(info.uploadID, this);
        }
        this.#renderAttachments();
        this.#syncSubmit();
        this.#emitAttachments();
      } catch {}
      return;
    }
    const input = h("input", { type: "file", accept: effectiveAccept });
    input.multiple = this.multiple;
    on(input, "change", () => {
      const files = Array.from(input.files ?? []);
      if (files.length > 0) emit<MkComposerFilesSelectedDetail>(this, "mk-files-selected", { files });
    });
    input.click();
  }

  async #startBlobUpload(blob: Blob, name: string, size: number, mimeType?: string, existing?: InternalAttachment): Promise<void> {
    const bridge = getMorningBridge();
    if (!bridge?.files?.upload) return;
    const epoch = this.#uploadEpoch;
    const entry: InternalAttachment = existing ?? {
      id: `att_${++attSeq}`,
      name: name || kitLabels.file(),
      size,
      mimeType,
      previewUrl: createPreviewUrl(blob, name, mimeType),
      status: "uploading",
      progress: 0,
      blob,
    };
    if (existing) {
      entry.status = "uploading";
      entry.progress = 0;
      entry.error = undefined;
      entry.uploadID = undefined;
    } else {
      this.#items.push(entry);
    }
    this.#renderAttachments();
    this.#syncSubmit();
    this.#emitAttachments();
    try {
      const info = await bridge.files.upload(blob, { name: entry.name });
      if (epoch !== this.#uploadEpoch || !this.isConnected || !this.#items.includes(entry)) {
        if (info?.uploadID) {
          discardUpload(info.uploadID);
          void bridge.files.cancel(info.uploadID).catch(() => {});
        }
        return;
      }
      entry.uploadID = info.uploadID;
      claimUpload(info.uploadID, this);
    } catch (err) {
      if (epoch !== this.#uploadEpoch || !this.isConnected || !this.#items.includes(entry)) return;
      entry.status = "error";
      entry.error = err instanceof Error ? err.message : kitLabels.uploadFailed();
      this.#renderAttachments();
      this.#syncSubmit();
      this.#emitAttachments();
    }
  }

  #removeEntry(entry: InternalAttachment, cancelBridge: boolean): void {
    const idx = this.#items.indexOf(entry);
    if (idx < 0) return;
    this.#items.splice(idx, 1);
    if (entry.uploadID) {
      releaseUpload(entry.uploadID);
      if (cancelBridge && entry.status === "uploading") {
        void getMorningBridge()?.files?.cancel(entry.uploadID).catch(() => {});
      }
    }
    revokePreviewUrl(entry.previewUrl);
    this.#renderAttachments();
    this.#syncSubmit();
    this.#emitAttachments();
  }

  #cancelAndRevokeAll(): void {
    const bridge = getMorningBridge();
    for (const item of this.#items) {
      if (item.uploadID) {
        releaseUpload(item.uploadID);
        if (item.status === "uploading") {
          void bridge?.files?.cancel(item.uploadID).catch(() => {});
        }
      }
      revokePreviewUrl(item.previewUrl);
    }
  }

  #emitAttachments(): void {
    const items: MkAttachmentState[] = this.#items.map((item) => ({
      id: item.id,
      ...(item.uploadID ? { uploadID: item.uploadID } : {}),
      name: item.name,
      size: item.size,
      ...(item.mimeType ? { mimeType: item.mimeType } : {}),
      ...(item.previewUrl ? { previewUrl: item.previewUrl } : {}),
      status: item.status,
      progress: item.progress,
      ...(item.file ? { file: { ...item.file } } : {}),
      ...(item.error ? { error: item.error } : {}),
    }));
    emit<MkComposerAttachmentsChangeDetail>(this, "mk-attachments-change", { items, uploading: this.uploading });
  }

  #renderAttachments(): void {
    if (this.#items.length === 0) {
      this.#attStrip.hidden = true;
      this.#attStrip.replaceChildren();
      return;
    }
    this.#attStrip.hidden = false;
    const nodes: HTMLElement[] = [];
    for (const item of this.#items) {
      const rmBtn = h(
        "button",
        { type: "button", class: "cb rm", "aria-label": kitLabels.removeAttachment(item.name) },
        createKitIconSvg("x", 11, 2),
      );
      on(rmBtn, "click", () => this.#removeEntry(item, true));

      const retryBtn =
        item.status === "error" && item.blob
          ? (() => {
              const btn = h(
                "button",
                { type: "button", class: "cb", "aria-label": kitLabels.retry(), title: item.error || kitLabels.uploadFailed() },
                createKitIconSvg("rotate-cw", 12, 2),
              );
              on(btn, "click", () => void this.#startBlobUpload(item.blob!, item.name, item.size, item.mimeType, item));
              return btn;
            })()
          : null;

      if (item.previewUrl) {
        const chip = h("div", { class: "ch im", "data-status": item.status }, h("img", { src: item.previewUrl, alt: item.name }));
        if (item.status === "uploading") {
          chip.append(h("div", { class: "co" }, item.progress > 0 ? `${item.progress}%` : createKitIconSvg("loader-circle", 14, 2)));
        } else if (retryBtn) {
          chip.append(h("div", { class: "co" }, retryBtn));
        }
        chip.append(rmBtn);
        nodes.push(chip);
      } else {
        const lead =
          item.status === "uploading"
            ? (() => {
                const icon = createKitIconSvg("loader-circle", 13, 2);
                icon.classList.add("sp");
                return icon;
              })()
            : createKitIconSvg("file-text", 13, 1.75);
        const chip = h(
          "div",
          { class: "ch", "data-status": item.status },
          lead,
          h("span", { class: "cn", title: item.error || item.name }, item.name),
          item.status === "uploading" && item.progress > 0 ? h("span", { class: "cp" }, `${item.progress}%`) : null,
          retryBtn,
          rmBtn,
        );
        nodes.push(chip);
      }
    }
    this.#attStrip.replaceChildren(...nodes);
  }

  #sync(): void {
    const disabled = this.disabled;
    const rows = this.maxRows;
    this.#shell.style.setProperty("--_rows", String(rows));
    putAttr(this.#shell, "data-disabled", disabled ? "true" : null);
    this.#ta.disabled = disabled;
    this.#ta.placeholder = this.placeholder;
    putAttr(this.#ta, "aria-label", getAttr(this, "aria-label") || this.placeholder || kitLabels.inputLabel());

    this.#attachBtn.hidden = !this.attachments;
    this.#attachBtn.disabled = disabled;
    putAttr(this.#attachBtn, "aria-label", kitLabels.attach());

    const submitText = this.submitLabel || kitLabels.send();
    putAttr(this.#submitBtn, "aria-label", submitText);
    putAttr(this.#submitBtn, "title", submitText);
    this.#syncSubmit();
  }

  #syncSubmit(): void {
    this.#submitBtn.disabled = !this.canSubmit;
    const icon = this.submitting ? createKitIconSvg("loader-circle", 16, 2) : createKitIconSvg("arrow-up", 16, 2);
    if (this.submitting) icon.classList.add("sp");
    this.#submitBtn.replaceChildren(icon);
  }

  #resize(): void {
    if (this.#useFieldSizing) {
      this.#ta.style.height = "";
      this.#ta.style.overflowY = "";
      return;
    }
    this.#ta.style.height = "auto";
    const cs = typeof getComputedStyle === "function" ? getComputedStyle(this.#ta) : null;
    const lh = Number.parseFloat(cs?.lineHeight || "") || 20;
    const padY = (Number.parseFloat(cs?.paddingTop || "") || 0) + (Number.parseFloat(cs?.paddingBottom || "") || 0);
    const minH = Math.ceil(1.5 * lh + padY);
    const maxH = Math.ceil(this.maxRows * lh + padY);
    const sh = this.#ta.scrollHeight || minH;
    this.#ta.style.height = `${Math.max(minH, Math.min(maxH, sh))}px`;
    this.#ta.style.overflowY = sh > maxH ? "auto" : "hidden";
  }
}

defineAttrProps(MkComposerElementImpl.prototype, [
  ["placeholder", "s", "placeholder"],
  ["disabled", "b", "disabled", false],
  ["submitting", "b", "submitting", false],
  ["attachments", "b", "attachments", false],
  ["accept", "s", "accept"],
  ["multiple", "b", "multiple", true],
  ["acceptDraftInsert", "b", "accept-draft-insert", true],
  ["maxRows", "n", "max-rows", 10],
  ["submitLabel", "s", "submit-label"],
]);
