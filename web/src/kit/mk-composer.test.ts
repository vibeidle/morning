// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import "./index";

type UploadListener = (frame: MorningViewUploadFrame) => void;
type DraftListener = (text: string) => boolean | void;

interface MockBridgeHandle {
  bridge: MorningViewBridge;
  emitUpload(frame: MorningViewUploadFrame): void;
  emitDraft(text: string): boolean;
  uploadMock: ReturnType<typeof vi.fn>;
  chooseMock: ReturnType<typeof vi.fn>;
  cancelMock: ReturnType<typeof vi.fn>;
  onUploadSpy: ReturnType<typeof vi.fn>;
  onDraftSpy: ReturnType<typeof vi.fn>;
}

function installMockBridge(): MockBridgeHandle {
  const uploadListeners = new Set<UploadListener>();
  const draftListeners = new Set<DraftListener>();
  const uploadMock = vi.fn();
  const chooseMock = vi.fn();
  const cancelMock = vi.fn().mockResolvedValue(undefined);
  const onUploadSpy = vi.fn((fn: UploadListener) => {
    uploadListeners.add(fn);
    return () => uploadListeners.delete(fn);
  });
  const onDraftSpy = vi.fn((fn: DraftListener) => {
    draftListeners.add(fn);
    return () => draftListeners.delete(fn);
  });

  const bridge = {
    context: { slot: "page", contextRevision: 1, locale: "en" },
    onContext: vi.fn((fn: (ctx: MorningViewContext) => void) => {
      fn({ slot: "page", contextRevision: 1, locale: "en" });
      return () => {};
    }),
    files: {
      url: (ref: string) => ref,
      get: vi.fn(),
      choose: chooseMock,
      upload: uploadMock,
      cancel: cancelMock,
      onUpload: onUploadSpy,
      save: vi.fn(),
    },
    ui: {
      onDraftInsert: onDraftSpy,
    },
  } as unknown as MorningViewBridge;

  Object.defineProperty(window, "morning", { value: bridge, configurable: true, writable: true });

  return {
    bridge,
    emitUpload(frame) {
      for (const fn of uploadListeners) fn(frame);
    },
    emitDraft(text) {
      let handled = false;
      for (const fn of draftListeners) {
        if (fn(text) !== false) handled = true;
      }
      return handled;
    },
    uploadMock,
    chooseMock,
    cancelMock,
    onUploadSpy,
    onDraftSpy,
  };
}

function getTextarea(el: MkComposerElement): HTMLTextAreaElement {
  return el.shadowRoot!.querySelector('textarea[part="textarea"]') as HTMLTextAreaElement;
}

afterEach(() => {
  document.body.innerHTML = "";
  delete (window as { morning?: unknown }).morning;
  vi.restoreAllMocks();
});

describe("<mk-composer> & singleton router", () => {
  it("keeps attachments strip and attach button hidden on freshly mounted default <mk-composer>", () => {
    const el = document.createElement("mk-composer") as MkComposerElement;
    const attBeforeMount = el.shadowRoot!.querySelector('[part="attachments"]') as HTMLElement;
    const attachBtnBeforeMount = el.shadowRoot!.querySelector('[part="attach-btn"]') as HTMLButtonElement;
    expect(attBeforeMount.hidden).toBe(true);
    expect(attBeforeMount.hasAttribute("hidden")).toBe(true);
    expect(attachBtnBeforeMount.hidden).toBe(true);
    expect(attachBtnBeforeMount.hasAttribute("hidden")).toBe(true);

    document.body.append(el);
    expect(attBeforeMount.hidden).toBe(true);
    expect(attBeforeMount.hasAttribute("hidden")).toBe(true);
    expect(attachBtnBeforeMount.hidden).toBe(true);
    expect(attachBtnBeforeMount.hasAttribute("hidden")).toBe(true);
  });

  it("K2-AC1: enforces P-10 CJK/WebKit IME 5 sequences (A/B/C1-C4/D1/D2)", () => {
    let now = 1000;
    vi.spyOn(performance, "now").mockImplementation(() => now);

    const el = document.createElement("mk-composer") as MkComposerElement;
    document.body.append(el);
    const ta = getTextarea(el);
    const submits: MkComposerSubmitDetail[] = [];
    el.addEventListener("mk-submit", (e) => submits.push((e as CustomEvent<MkComposerSubmitDetail>).detail));

    el.value = "你好";

    const enterA = new KeyboardEvent("keydown", { key: "Enter", cancelable: true, bubbles: true });
    ta.dispatchEvent(enterA);
    expect(enterA.defaultPrevented).toBe(true);
    expect(submits).toHaveLength(1);
    expect(submits[0].text).toBe("你好");

    const shiftB = new KeyboardEvent("keydown", { key: "Enter", shiftKey: true, cancelable: true, bubbles: true });
    ta.dispatchEvent(shiftB);
    expect(shiftB.defaultPrevented).toBe(false);
    expect(submits).toHaveLength(1);

    ta.dispatchEvent(new Event("compositionstart"));
    const enterC1 = new KeyboardEvent("keydown", { key: "Enter", isComposing: true, cancelable: true, bubbles: true });
    ta.dispatchEvent(enterC1);
    expect(enterC1.defaultPrevented).toBe(false);
    expect(submits).toHaveLength(1);

    const enterC2 = new KeyboardEvent("keydown", { key: "Enter", cancelable: true, bubbles: true });
    Object.defineProperty(enterC2, "keyCode", { value: 229 });
    ta.dispatchEvent(enterC2);
    expect(enterC2.defaultPrevented).toBe(false);
    expect(submits).toHaveLength(1);

    ta.dispatchEvent(new Event("compositionend"));
    now += 12;
    const enterC3 = new KeyboardEvent("keydown", { key: "Enter", cancelable: true, bubbles: true });
    ta.dispatchEvent(enterC3);
    expect(enterC3.defaultPrevented).toBe(false);
    expect(submits).toHaveLength(1);

    now += 10;
    const enterC4 = new KeyboardEvent("keydown", { key: "Enter", cancelable: true, bubbles: true });
    ta.dispatchEvent(enterC4);
    expect(enterC4.defaultPrevented).toBe(true);
    expect(submits).toHaveLength(2);

    ta.dispatchEvent(new Event("compositionstart"));
    ta.dispatchEvent(new Event("compositionend"));
    now += 60;
    const enterD1 = new KeyboardEvent("keydown", { key: "Enter", cancelable: true, bubbles: true });
    ta.dispatchEvent(enterD1);
    expect(enterD1.defaultPrevented).toBe(true);
    expect(submits).toHaveLength(3);

    ta.dispatchEvent(new Event("compositionstart"));
    ta.dispatchEvent(new Event("compositionend"));
    now += 10;
    ta.dispatchEvent(new KeyboardEvent("keydown", { key: "a", cancelable: true, bubbles: true }));
    now += 10;
    const enterD2 = new KeyboardEvent("keydown", { key: "Enter", cancelable: true, bubbles: true });
    ta.dispatchEvent(enterD2);
    expect(enterD2.defaultPrevented).toBe(true);
    expect(submits).toHaveLength(4);
  });

  it("K2-AC2: preserves draft+attachments on failed submit (L-009), routes draft.insert to single focused composer, and declines when disabled", async () => {
    const mock = installMockBridge();

    const mainComp = document.createElement("mk-composer") as MkComposerElement;
    mainComp.attachments = true;
    const sideComp = document.createElement("mk-composer") as MkComposerElement;
    sideComp.attachments = true;
    document.body.append(mainComp, sideComp);

    expect(mock.onUploadSpy).toHaveBeenCalledTimes(1);
    expect(mock.onDraftSpy).toHaveBeenCalledTimes(1);

    mainComp.value = "unsent draft";
    mock.uploadMock.mockResolvedValueOnce({ uploadID: "up_l009", name: "doc.pdf", size: 512 });
    await mainComp.addFiles([new File(["pdf"], "doc.pdf", { type: "application/pdf" })]);
    mock.emitUpload({
      uploadID: "up_l009",
      origin: "upload",
      name: "doc.pdf",
      size: 512,
      status: "ready",
      loaded: 512,
      total: 512,
      file: { ref: "media://file_0000000000e008000000000001", name: "doc.pdf", size: 512 },
    });

    let capturedDetail: MkComposerSubmitDetail | null = null;
    mainComp.addEventListener("mk-submit", (e) => {
      expect(e.cancelable).toBe(false);
      capturedDetail = (e as CustomEvent<MkComposerSubmitDetail>).detail;
    });
    getTextarea(mainComp).dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", cancelable: true, bubbles: true }));
    expect(capturedDetail).not.toBeNull();
    expect(capturedDetail!.text).toBe("unsent draft");
    expect(capturedDetail!.files).toHaveLength(1);
    expect(mainComp.value).toBe("unsent draft");
    expect(mainComp.readyFiles).toHaveLength(1);

    capturedDetail!.reset();
    expect(mainComp.value).toBe("");
    expect(mainComp.readyFiles).toHaveLength(0);

    mainComp.value = "Main ";
    sideComp.value = "Side ";
    sideComp.focus();
    const ok1 = mock.emitDraft("inserted!");
    expect(ok1).toBe(true);
    expect(sideComp.value).toBe("Side inserted!");
    expect(getTextarea(sideComp).selectionStart).toBe("Side inserted!".length);
    expect(getTextarea(sideComp).selectionEnd).toBe("Side inserted!".length);
    expect(mainComp.value).toBe("Main ");

    mainComp.acceptDraftInsert = false;
    sideComp.disabled = true;
    const ok2 = mock.emitDraft("should fail");
    expect(ok2).toBe(false);
    expect(sideComp.value).toBe("Side inserted!");
  });

  it("K2-AC5: routes desktop drop point to [data-mk-drop-scope] thread composer and buffers early upload frames before promise resolves", async () => {
    const mock = installMockBridge();

    const mainScope = document.createElement("div");
    mainScope.setAttribute("data-mk-drop-scope", "main");
    const mainComp = document.createElement("mk-composer") as MkComposerElement;
    mainComp.attachments = true;
    mainScope.append(mainComp);

    const threadScope = document.createElement("div");
    threadScope.setAttribute("data-mk-drop-scope", "thread");
    const threadTarget = document.createElement("div");
    const threadComp = document.createElement("mk-composer") as MkComposerElement;
    threadComp.attachments = true;
    threadScope.append(threadTarget, threadComp);

    document.body.append(mainScope, threadScope);
    mainComp.focus();

    document.elementFromPoint = vi.fn((x: number, y: number) => (x > 500 && y > 0 ? threadTarget : mainScope));

    mock.emitUpload({
      uploadID: "up_drop_1",
      origin: "drop",
      point: { x: 640, y: 220 },
      name: "thread-shot.png",
      size: 2048,
      status: "uploading",
      loaded: 512,
      total: 2048,
    });
    mock.emitUpload({
      uploadID: "up_drop_1",
      origin: "drop",
      point: { x: 640, y: 220 },
      name: "thread-shot.png",
      size: 2048,
      status: "ready",
      loaded: 2048,
      total: 2048,
      file: { ref: "media://file_0000000000e008000000000002", name: "thread-shot.png", mimeType: "image/png", size: 2048 },
    });

    expect(threadComp.readyFiles).toHaveLength(1);
    expect(threadComp.readyFiles[0].name).toBe("thread-shot.png");
    expect(mainComp.readyFiles).toHaveLength(0);

    let resolveUpload!: (info: MorningViewUploadInfo) => void;
    mock.uploadMock.mockImplementationOnce(
      () =>
        new Promise<MorningViewUploadInfo>((resolve) => {
          resolveUpload = resolve;
        }),
    );

    const pendingPromise = mainComp.addFiles([new File(["hello"], "early.txt", { type: "text/plain" })]);
    mock.emitUpload({
      uploadID: "up_early_1",
      origin: "upload",
      name: "early.txt",
      size: 5,
      status: "uploading",
      loaded: 2,
      total: 5,
    });
    mock.emitUpload({
      uploadID: "up_early_1",
      origin: "upload",
      name: "early.txt",
      size: 5,
      status: "ready",
      loaded: 5,
      total: 5,
      file: { ref: "media://file_0000000000e008000000000003", name: "early.txt", size: 5 },
    });

    expect(threadComp.readyFiles).toHaveLength(1);
    expect(mainComp.readyFiles).toHaveLength(0);

    resolveUpload({ uploadID: "up_early_1", name: "early.txt", size: 5 });
    await pendingPromise;

    expect(mainComp.readyFiles).toHaveLength(1);
    expect(mainComp.readyFiles[0].ref).toBe("media://file_0000000000e008000000000003");
    expect(threadComp.readyFiles).toHaveLength(1);

    mainComp.acceptDrops = false;
    threadComp.acceptDrops = false;
    const channelOwnFrames: MorningViewUploadFrame[] = [];
    mock.bridge.files.onUpload((f) => channelOwnFrames.push(f));
    mock.emitUpload({
      uploadID: "up_unclaimed",
      origin: "drop",
      point: { x: 640, y: 220 },
      name: "other.bin",
      size: 10,
      status: "ready",
      loaded: 10,
      total: 10,
      file: { ref: "media://file_0000000000e008000000000004", name: "other.bin", size: 10 },
    });
    expect(channelOwnFrames).toHaveLength(1);
    expect(mainComp.readyFiles).toHaveLength(1);
    expect(threadComp.readyFiles).toHaveLength(1);
  });

  it("preserves cursor on equal value setter (C-4), cancels+revokes on disconnect, and emits mk-files-selected without window.morning", async () => {
    const createUrlSpy = vi.spyOn(URL, "createObjectURL").mockReturnValue("blob:preview-1");
    const revokeUrlSpy = vi.spyOn(URL, "revokeObjectURL").mockImplementation(() => {});

    const standalone = document.createElement("mk-composer") as MkComposerElement;
    standalone.setAttribute("value", "initial");
    document.body.append(standalone);
    expect(standalone.value).toBe("initial");

    const ta = getTextarea(standalone);
    ta.setSelectionRange(2, 5);
    standalone.value = "initial";
    expect(ta.selectionStart).toBe(2);
    expect(ta.selectionEnd).toBe(5);
    standalone.value = "updated";
    expect(standalone.getAttribute("value")).toBe("initial");

    const selected: File[][] = [];
    standalone.addEventListener("mk-files-selected", (e) =>
      selected.push((e as CustomEvent<MkComposerFilesSelectedDetail>).detail.files),
    );
    await standalone.addFiles([new File(["x"], "a.txt")]);
    expect(selected).toHaveLength(1);
    expect(selected[0][0].name).toBe("a.txt");
    standalone.remove();

    const mock = installMockBridge();
    mock.uploadMock.mockResolvedValueOnce({ uploadID: "up_cancel_me", name: "img.png", size: 42 });
    const comp = document.createElement("mk-composer") as MkComposerElement;
    comp.attachments = true;
    document.body.append(comp);
    await comp.addFiles([new File(["png"], "img.png", { type: "image/png" })]);
    expect(comp.uploading).toBe(true);
    expect(comp.canSubmit).toBe(false);
    expect(createUrlSpy).toHaveBeenCalledTimes(1);

    comp.remove();
    expect(mock.cancelMock).toHaveBeenCalledWith("up_cancel_me");
    expect(revokeUrlSpy).toHaveBeenCalledWith("blob:preview-1");
  });

  it("M1: cancels and discards pending files.upload and files.choose RPCs when disconnected or reset before resolution", async () => {
    const mock = installMockBridge();

    const activeSibling = document.createElement("mk-composer") as MkComposerElement;
    activeSibling.attachments = true;
    const victimDisconnect = document.createElement("mk-composer") as MkComposerElement;
    victimDisconnect.attachments = true;
    const victimReset = document.createElement("mk-composer") as MkComposerElement;
    victimReset.attachments = true;
    const victimChoose = document.createElement("mk-composer") as MkComposerElement;
    victimChoose.attachments = true;
    document.body.append(activeSibling, victimDisconnect, victimReset, victimChoose);

    let resolveDisconnectUpload!: (info: MorningViewUploadInfo) => void;
    mock.uploadMock.mockImplementationOnce(
      () =>
        new Promise<MorningViewUploadInfo>((resolve) => {
          resolveDisconnectUpload = resolve;
        }),
    );

    const pDisconnect = victimDisconnect.addFiles([new File(["abc"], "gone.png", { type: "image/png" })]);
    mock.emitUpload({
      uploadID: "up_pending_disconnect",
      origin: "upload",
      name: "gone.png",
      size: 3,
      status: "uploading",
      loaded: 1,
      total: 3,
    });
    victimDisconnect.remove();
    resolveDisconnectUpload({ uploadID: "up_pending_disconnect", name: "gone.png", size: 3 });
    await pDisconnect;

    expect(mock.cancelMock).toHaveBeenCalledWith("up_pending_disconnect");
    expect(victimDisconnect.readyFiles).toHaveLength(0);
    expect(victimDisconnect.shadowRoot!.querySelector('[part="attachments"]')?.children.length).toBe(0);

    mock.emitUpload({
      uploadID: "up_pending_disconnect",
      origin: "upload",
      name: "gone.png",
      size: 3,
      status: "ready",
      loaded: 3,
      total: 3,
      file: { ref: "media://file_0000000000e008000000000010", name: "gone.png", size: 3 },
    });
    expect(activeSibling.readyFiles).toHaveLength(0);
    expect(victimDisconnect.readyFiles).toHaveLength(0);

    let resolveResetUpload!: (info: MorningViewUploadInfo) => void;
    mock.uploadMock.mockImplementationOnce(
      () =>
        new Promise<MorningViewUploadInfo>((resolve) => {
          resolveResetUpload = resolve;
        }),
    );

    const pReset = victimReset.addFiles([new File(["xyz"], "reset.txt", { type: "text/plain" })]);
    mock.emitUpload({
      uploadID: "up_pending_reset",
      origin: "upload",
      name: "reset.txt",
      size: 3,
      status: "uploading",
      loaded: 1,
      total: 3,
    });
    victimReset.reset();
    resolveResetUpload({ uploadID: "up_pending_reset", name: "reset.txt", size: 3 });
    await pReset;

    expect(mock.cancelMock).toHaveBeenCalledWith("up_pending_reset");
    expect(victimReset.readyFiles).toHaveLength(0);
    expect(victimReset.shadowRoot!.querySelector('[part="attachments"]')?.children.length).toBe(0);

    mock.emitUpload({
      uploadID: "up_pending_reset",
      origin: "upload",
      name: "reset.txt",
      size: 3,
      status: "ready",
      loaded: 3,
      total: 3,
      file: { ref: "media://file_0000000000e008000000000011", name: "reset.txt", size: 3 },
    });
    expect(victimReset.readyFiles).toHaveLength(0);
    expect(activeSibling.readyFiles).toHaveLength(0);

    let resolveChoose!: (infos: MorningViewUploadInfo[]) => void;
    mock.chooseMock.mockImplementationOnce(
      () =>
        new Promise<MorningViewUploadInfo[]>((resolve) => {
          resolveChoose = resolve;
        }),
    );

    const attachBtn = victimChoose.shadowRoot!.querySelector('button[part="attach-btn"]') as HTMLButtonElement;
    attachBtn.click();
    mock.emitUpload({
      uploadID: "up_pending_choose",
      origin: "choose",
      name: "picked.pdf",
      size: 128,
      status: "uploading",
      loaded: 32,
      total: 128,
    });
    victimChoose.remove();
    resolveChoose([{ uploadID: "up_pending_choose", name: "picked.pdf", size: 128 }]);
    await vi.waitFor(() => {
      expect(mock.cancelMock).toHaveBeenCalledWith("up_pending_choose");
    });

    expect(victimChoose.readyFiles).toHaveLength(0);
    expect(victimChoose.shadowRoot!.querySelector('[part="attachments"]')?.children.length).toBe(0);

    mock.emitUpload({
      uploadID: "up_pending_choose",
      origin: "choose",
      name: "picked.pdf",
      size: 128,
      status: "ready",
      loaded: 128,
      total: 128,
      file: { ref: "media://file_0000000000e008000000000012", name: "picked.pdf", size: 128 },
    });
    expect(victimChoose.readyFiles).toHaveLength(0);
    expect(activeSibling.readyFiles).toHaveLength(0);
  });
});
