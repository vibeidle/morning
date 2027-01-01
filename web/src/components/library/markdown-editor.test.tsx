// @vitest-environment jsdom
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { EvidencePeekProvider } from "@/components/evidence-peek";
import { client } from "@/lib/api";
import { markdownRoundTrips, unescapeGitHubCallouts } from "@/lib/markdown-roundtrip";
import { libraryLink, type LibraryNode } from "@/lib/library";
import { RefsProvider, type LibraryRefs } from "@/lib/library-refs";
import { chooseLocale } from "@/locales/locale-state";
import { shellText as t } from "@/locales/library";
import { DocumentEditor } from "./document";
import { MarkdownEditor } from "./markdown-editor";

vi.hoisted(() => {
  window.scrollTo = (() => {}) as typeof window.scrollTo;
  if (!Range.prototype.getClientRects) {
    Range.prototype.getClientRects = (() => ({ length: 0, item: () => null, [Symbol.iterator]: function* () {} })) as unknown as typeof Range.prototype.getClientRects;
  }
  if (!Range.prototype.getBoundingClientRect) {
    Range.prototype.getBoundingClientRect = (() => ({ x: 0, y: 0, width: 0, height: 0, top: 0, left: 0, right: 0, bottom: 0, toJSON: () => ({}) })) as unknown as typeof Range.prototype.getBoundingClientRect;
  }
  if (!document.elementsFromPoint) {
    document.elementsFromPoint = () => [];
  }
  if (!HTMLElement.prototype.scrollIntoView) {
    HTMLElement.prototype.scrollIntoView = () => {};
  }
  globalThis.ResizeObserver = class {
    observe() {}
    unobserve() {}
    disconnect() {}
  } as never;
});

const okJSON = (data: unknown) => ({ data: { code: "ok", data }, response: new Response(null) }) as never;

beforeEach(() => {
  chooseLocale("en");
});

afterEach(() => {
  cleanup();
  chooseLocale("");
  vi.restoreAllMocks();
});

describe("MarkdownEditor mention chips and link interaction", () => {
  const groupURI = "morning://channels/ch_1/groups/grp_1";
  const msgURI = "morning://channels/ch_1/sessions/grp_1/messages/m_12";
  const refs: LibraryRefs = {
    identities: {
      [groupURI]: {
        kind: "group",
        name: "Product Room",
        channelID: "ch_1",
        channelName: "Discord",
        sourceID: "grp_1",
      },
    },
    sessions: {
      "morning://channels/ch_1/sessions/grp_1": {
        channelID: "ch_1",
        sessionID: "grp_1",
        name: "Product Room",
        channelName: "Discord",
      },
    },
    files: {
      node_tbl1: { path: "/collections/Discord/Product Room/Topics", kind: "table" },
    },
  };

  function mountEditor(markdown: string, onNavigate: (path: string) => void) {
    const cache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    return render(
      <QueryClientProvider client={cache}>
        <RefsProvider refs={refs}>
          <EvidencePeekProvider>
            <MarkdownEditor
              value={markdown}
              refs={refs}
              onChange={() => {}}
              onBlur={() => {}}
              onSource={() => {}}
              navigate={onNavigate}
              resolveLink={(href) => libraryLink(href)}
            />
          </EvidencePeekProvider>
        </RefsProvider>
      </QueryClientProvider>,
    );
  }

  it("navigates on a single click for first-line chip, mid-doc chip, and opens EvidencePeek on single click for message chip", async () => {
    const navigate = vi.fn();
    vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
      if (path === "/api/v1/channels/{channelID}/sessions/{sessionID}/messages/{messageID}/context") {
        const target = {
          id: "m_12",
          channelID: "ch_1",
          sessionID: "grp_1",
          senderName: "Alice",
          content: "First-click EvidencePeek works",
          time: "2026-12-08T10:00:00Z",
          type: "text",
          isSelf: false,
        };
        return okJSON({ target, items: [target] });
      }
      throw new Error(`Unexpected GET ${path}`);
    });

    const doc = [
      `[Product Room](${groupURI})`,
      "",
      `See [Topics](morning://files/node_tbl1) and [Evidence](${msgURI}) for details.`,
    ].join("\n");

    mountEditor(doc, navigate);

    const firstLineLink = await screen.findByRole("link", { name: "Product Room" });
    const midDocLink = await screen.findByRole("link", { name: "Topics" });
    const evidenceBtn = await screen.findByRole("button", { name: "Evidence" });

    const firstDown = new MouseEvent("mousedown", { bubbles: true, cancelable: true, button: 0 });
    firstLineLink.dispatchEvent(firstDown);
    expect(firstDown.defaultPrevented).toBe(true);
    fireEvent.click(firstLineLink);
    expect(navigate).toHaveBeenCalledTimes(1);
    expect(navigate).toHaveBeenLastCalledWith(`/entities?uri=${encodeURIComponent(groupURI)}`);

    const midDown = new MouseEvent("mousedown", { bubbles: true, cancelable: true, button: 0 });
    midDocLink.dispatchEvent(midDown);
    expect(midDown.defaultPrevented).toBe(true);
    fireEvent.click(midDocLink);
    expect(navigate).toHaveBeenCalledTimes(2);
    expect(navigate).toHaveBeenLastCalledWith("/library?nodeID=node_tbl1");

    const msgDown = new MouseEvent("mousedown", { bubbles: true, cancelable: true, button: 0 });
    evidenceBtn.dispatchEvent(msgDown);
    expect(msgDown.defaultPrevented).toBe(true);
    fireEvent.click(evidenceBtn);
    expect(await screen.findByText("First-click EvidencePeek works")).toBeTruthy();
  });

  it("keeps chip rendered when focused cursor is adjacent (open interval) and requires Cmd/Ctrl+Click on exposed native internal links", async () => {
    const navigate = vi.fn();
    const doc = `[Product Room](${groupURI}) trailing text`;
    const { container } = mountEditor(doc, navigate);

    await screen.findByRole("link", { name: "Product Room" });
    const pm = container.querySelector(".ProseMirror") as HTMLElement;
    expect(pm).not.toBeNull();

    fireEvent.focus(pm);
    await waitFor(() => {
      expect(screen.getByRole("link", { name: "Product Room" })).toBeTruthy();
    });

    const rawAnchor = pm.querySelector("a[data-document-link]") as HTMLAnchorElement;
    expect(rawAnchor).not.toBeNull();
    fireEvent.click(rawAnchor, { button: 0 });
    expect(navigate).not.toHaveBeenCalled();

    fireEvent.click(rawAnchor, { button: 0, metaKey: true });
    expect(navigate).toHaveBeenCalledTimes(1);
    expect(navigate).toHaveBeenCalledWith(`/entities?uri=${encodeURIComponent(groupURI)}`);
  });
});

function selectElementText(element: Node) {
  const range = document.createRange();
  range.selectNodeContents(element);
  const selection = window.getSelection();
  selection?.removeAllRanges();
  selection?.addRange(range);
  fireEvent(document, new Event("selectionchange"));
}

function placeCaretAtEnd(element: Node) {
  const range = document.createRange();
  range.selectNodeContents(element);
  range.collapse(false);
  const selection = window.getSelection();
  selection?.removeAllRanges();
  selection?.addRange(range);
  fireEvent(document, new Event("selectionchange"));
}

describe("MarkdownEditor formatting shortcuts, link popover, and document Cmd+F find", () => {
  it("supports inline shortcuts (Cmd+B/I/E, Cmd+Shift+X), macOS Digit code headings (Cmd+Opt+1/2/3/0), lists (Cmd+Shift+7/8/9), quote (Cmd+Shift+B), Tab indent, and Cmd+K link popover", async () => {
    const cache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const latestMarkdown = { value: "Hello world" };
    const { container } = render(
      <QueryClientProvider client={cache}>
        <RefsProvider refs={{}}>
          <EvidencePeekProvider>
            <MarkdownEditor
              value="Hello world"
              onChange={(next) => { latestMarkdown.value = next; }}
              onBlur={() => {}}
              onSource={() => {}}
              navigate={() => {}}
              resolveLink={(href) => libraryLink(href)}
            />
          </EvidencePeekProvider>
        </RefsProvider>
      </QueryClientProvider>,
    );

    await waitFor(() => expect(container.querySelector(".ProseMirror p")?.textContent).toBe("Hello world"));
    const pm = container.querySelector(".ProseMirror") as HTMLElement;
    const paragraph = pm.querySelector("p")!;
    pm.focus();
    selectElementText(paragraph.firstChild!);

    fireEvent.keyDown(pm, { key: "e", code: "KeyE", metaKey: true });
    await waitFor(() => expect(pm.querySelector("code")?.textContent).toBe("Hello world"));

    fireEvent.keyDown(pm, { key: "e", code: "KeyE", metaKey: true });
    await waitFor(() => expect(pm.querySelector("code")).toBeNull());

    selectElementText(pm.querySelector("p")!.firstChild!);
    fireEvent.keyDown(pm, { key: "X", code: "KeyX", metaKey: true, shiftKey: true });
    await waitFor(() => expect(pm.querySelector("del, s")?.textContent).toBe("Hello world"));
    fireEvent.keyDown(pm, { key: "X", code: "KeyX", metaKey: true, shiftKey: true });
    await waitFor(() => expect(pm.querySelector("del, s")).toBeNull());

    selectElementText(pm.querySelector("p")!.firstChild!);
    fireEvent.keyDown(pm, { key: "k", code: "KeyK", metaKey: true });
    const linkDialog = await screen.findByRole("dialog", { name: t("DocLinkURL") });
    const urlInput = within(linkDialog).getByRole<HTMLInputElement>("textbox", { name: t("DocLinkURL") });
    expect(document.activeElement).toBe(urlInput);
    fireEvent.change(urlInput, { target: { value: "https://example.com" } });
    fireEvent.keyDown(urlInput, { key: "Enter" });
    await waitFor(() => expect(pm.querySelector('a[href="https://example.com"]')?.textContent).toBe("Hello world"));

    fireEvent.keyDown(pm, { key: "k", code: "KeyK", metaKey: true });
    const reopenDialog = await screen.findByRole("dialog", { name: t("DocLinkURL") });
    const reopenInput = within(reopenDialog).getByRole<HTMLInputElement>("textbox", { name: t("DocLinkURL") });
    expect(reopenInput.value).toBe("https://example.com");
    fireEvent.keyDown(reopenInput, { key: "Escape" });
    await waitFor(() => expect(screen.queryByRole("dialog", { name: t("DocLinkURL") })).toBeNull());

    placeCaretAtEnd(pm.querySelector("p")!);
    fireEvent.keyDown(pm, { key: "¡", code: "Digit1", metaKey: true, altKey: true });
    await waitFor(() => expect(pm.querySelector("h1")?.textContent).toBe("Hello world"));

    fireEvent.keyDown(pm, { key: "™", code: "Digit2", metaKey: true, altKey: true });
    await waitFor(() => expect(pm.querySelector("h2")?.textContent).toBe("Hello world"));

    fireEvent.keyDown(pm, { key: "£", code: "Digit3", metaKey: true, altKey: true });
    await waitFor(() => expect(pm.querySelector("h3")?.textContent).toBe("Hello world"));

    fireEvent.keyDown(pm, { key: "º", code: "Digit0", metaKey: true, altKey: true });
    await waitFor(() => expect(pm.querySelector("h3")).toBeNull());
    expect(pm.querySelector("p")?.textContent).toBe("Hello world");

    fireEvent.keyDown(pm, { key: "&", code: "Digit7", metaKey: true, shiftKey: true });
    await waitFor(() => expect(pm.querySelector("ol li")?.textContent).toContain("Hello world"));

    fireEvent.keyDown(pm, { key: "*", code: "Digit8", metaKey: true, shiftKey: true });
    await waitFor(() => expect(pm.querySelector("ul li")?.textContent).toContain("Hello world"));
    expect(pm.querySelector("ol")).toBeNull();

    fireEvent.keyDown(pm, { key: "(", code: "Digit9", metaKey: true, shiftKey: true });
    await waitFor(() => expect(pm.querySelector('ul li input[type="checkbox"]')).not.toBeNull());

    fireEvent.keyDown(pm, { key: "(", code: "Digit9", metaKey: true, shiftKey: true });
    await waitFor(() => expect(pm.querySelector("ul")).toBeNull());

    fireEvent.keyDown(pm, { key: "B", code: "KeyB", metaKey: true, shiftKey: true });
    await waitFor(() => expect(pm.querySelector("blockquote")?.textContent).toContain("Hello world"));
    fireEvent.keyDown(pm, { key: "B", code: "KeyB", metaKey: true, shiftKey: true });
    await waitFor(() => expect(pm.querySelector("blockquote")).toBeNull());
    cache.clear();
  });

  it("indents and outdents list items on Tab / Shift+Tab without leaving the editor", async () => {
    const cache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const { container } = render(
      <QueryClientProvider client={cache}>
        <RefsProvider refs={{}}>
          <EvidencePeekProvider>
            <MarkdownEditor
              value={"- First item\n- Second item"}
              onChange={() => {}}
              onBlur={() => {}}
              onSource={() => {}}
              navigate={() => {}}
              resolveLink={(href) => libraryLink(href)}
            />
          </EvidencePeekProvider>
        </RefsProvider>
      </QueryClientProvider>,
    );

    await waitFor(() => expect(container.querySelectorAll(".ProseMirror li")).toHaveLength(2));
    const pm = container.querySelector(".ProseMirror") as HTMLElement;
    const secondItem = pm.querySelectorAll("li")[1].querySelector("p")!;
    pm.focus();
    placeCaretAtEnd(secondItem);

    const tabEvent = new KeyboardEvent("keydown", { key: "Tab", code: "Tab", bubbles: true, cancelable: true });
    pm.dispatchEvent(tabEvent);
    expect(tabEvent.defaultPrevented).toBe(true);
    await waitFor(() => expect(pm.querySelectorAll("ul ul li")).toHaveLength(1));

    const shiftTabEvent = new KeyboardEvent("keydown", { key: "Tab", code: "Tab", shiftKey: true, bubbles: true, cancelable: true });
    pm.dispatchEvent(shiftTabEvent);
    expect(shiftTabEvent.defaultPrevented).toBe(true);
    await waitFor(() => expect(pm.querySelectorAll("ul ul li")).toHaveLength(0));
    cache.clear();
  });

  it("opens document find bar on Cmd+F, highlights and cycles matches on Enter / Shift+Enter, and clears highlights on Escape", async () => {
    const cache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const node: LibraryNode = {
      id: "doc_1",
      path: "/Notes/Roadmap.md",
      kind: "document",
      etag: "e1",
      content: "Alpha launch plan\n\nSecond alpha milestone\n\nFinal ALPHA review",
    };

    const { container } = render(
      <QueryClientProvider client={cache}>
        <EvidencePeekProvider>
          <DocumentEditor
            initial={node}
            navigate={() => {}}
            renderHeader={() => <div data-testid="doc-header" />}
          />
        </EvidencePeekProvider>
      </QueryClientProvider>,
    );

    await waitFor(() => expect(container.querySelector(".ProseMirror")?.textContent).toContain("Alpha launch plan"));
    expect(container.querySelector("[data-document-find-bar]")).toBeNull();

    fireEvent.keyDown(window, { key: "f", code: "KeyF", metaKey: true });
    const findInput = await screen.findByRole<HTMLInputElement>("textbox", { name: t("DocFindPlaceholder") });
    expect(document.activeElement).toBe(findInput);

    fireEvent.change(findInput, { target: { value: "alpha" } });
    await waitFor(() => expect(screen.getByTestId("doc-find-count").textContent).toBe("1 / 3"));
    expect(container.querySelectorAll('[data-doc-find-match="true"]')).toHaveLength(3);
    expect(container.querySelector('[data-doc-find-active="true"]')?.textContent).toBe("Alpha");

    fireEvent.keyDown(findInput, { key: "Enter" });
    await waitFor(() => expect(screen.getByTestId("doc-find-count").textContent).toBe("2 / 3"));
    expect(container.querySelector('[data-doc-find-active="true"]')?.textContent).toBe("alpha");

    fireEvent.keyDown(findInput, { key: "Enter", shiftKey: true });
    await waitFor(() => expect(screen.getByTestId("doc-find-count").textContent).toBe("1 / 3"));

    fireEvent.keyDown(findInput, { key: "Enter", shiftKey: true });
    await waitFor(() => expect(screen.getByTestId("doc-find-count").textContent).toBe("3 / 3"));
    expect(container.querySelector('[data-doc-find-active="true"]')?.textContent).toBe("ALPHA");

    fireEvent.change(findInput, { target: { value: "nonexistent" } });
    await waitFor(() => expect(screen.getByTestId("doc-find-count").textContent).toBe("0 / 0"));
    expect(container.querySelectorAll('[data-doc-find-match="true"]')).toHaveLength(0);

    fireEvent.keyDown(findInput, { key: "Escape" });
    await waitFor(() => expect(container.querySelector("[data-document-find-bar]")).toBeNull());
    expect(container.querySelectorAll('[data-doc-find-match="true"]')).toHaveLength(0);
    cache.clear();
  });

  it("closes the Cmd+K link popover when syncVersion refreshes the document so links are never applied to shifted text", async () => {
    const cache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const renderEditor = (value: string, syncVersion: number) => (
      <QueryClientProvider client={cache}>
        <RefsProvider refs={{}}>
          <EvidencePeekProvider>
            <MarkdownEditor
              value={value}
              syncVersion={syncVersion}
              onChange={() => {}}
              onBlur={() => {}}
              onSource={() => {}}
              navigate={() => {}}
              resolveLink={(href) => libraryLink(href)}
            />
          </EvidencePeekProvider>
        </RefsProvider>
      </QueryClientProvider>
    );

    const { container, rerender } = render(renderEditor("Hello world", 0));
    await waitFor(() => expect(container.querySelector(".ProseMirror p")?.textContent).toBe("Hello world"));
    const pm = container.querySelector(".ProseMirror") as HTMLElement;
    pm.focus();
    selectElementText(pm.querySelector("p")!.firstChild!);

    fireEvent.keyDown(pm, { key: "k", code: "KeyK", metaKey: true });
    await screen.findByRole("dialog", { name: t("DocLinkURL") });

    rerender(renderEditor("Intro paragraph ahead\n\nHello world", 1));
    await waitFor(() => expect(pm.textContent).toContain("Intro paragraph ahead"));
    await waitFor(() => expect(screen.queryByRole("dialog", { name: t("DocLinkURL") })).toBeNull());
    expect(pm.querySelector("a")).toBeNull();
    cache.clear();
  });

  it("aligns TOC with Setext and ATX headings, binds IntersectionObserver after editor mount, and scrolls to initial #doc-h-1 hash", async () => {
    const observedIDs: string[] = [];
    const OriginalIO = globalThis.IntersectionObserver;
    const scrolled: string[] = [];
    const originalScrollIntoView = HTMLElement.prototype.scrollIntoView;
    HTMLElement.prototype.scrollIntoView = function () {
      if (this.id) scrolled.push(this.id);
    };
    globalThis.IntersectionObserver = class {
      observe(el: Element) {
        if (el.id) observedIDs.push(el.id);
      }
      unobserve() {}
      disconnect() {}
    } as never;

    const prevHash = window.location.hash;
    window.history.replaceState(null, "", "#doc-h-1");
    const cache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    try {
      const { container } = render(
        <QueryClientProvider client={cache}>
          <EvidencePeekProvider>
            <DocumentEditor
              initial={{
                id: "doc_toc",
                path: "/Notes/TOC.md",
                kind: "document",
                etag: "e1",
                content: "Alpha Setext\n============\n\nIntro paragraph.\n\n## Beta Section\n\nDetails here.\n",
              }}
              navigate={() => {}}
              renderHeader={() => <div data-testid="doc-header" />}
            />
          </EvidencePeekProvider>
        </QueryClientProvider>,
      );

      await waitFor(() => expect(container.querySelector("#doc-h-1")).not.toBeNull());
      await waitFor(() => expect(observedIDs).toEqual(expect.arrayContaining(["doc-h-0", "doc-h-1"])));
      const tocLinks = Array.from(container.querySelectorAll('[data-doc-toc] a'));
      expect(tocLinks.map(a => [a.getAttribute("href"), a.textContent])).toEqual([
        ["#doc-h-0", "Alpha Setext"],
        ["#doc-h-1", "Beta Section"],
      ]);
      expect(scrolled).toContain("doc-h-1");
      expect(tocLinks[1]?.getAttribute("aria-current")).toBe("location");
    } finally {
      window.history.replaceState(null, "", prevHash || window.location.pathname);
      globalThis.IntersectionObserver = OriginalIO;
      HTMLElement.prototype.scrollIntoView = originalScrollIntoView;
      cache.clear();
    }
  });

  it("preserves all five GitHub callout markers unescaped after editing an unrelated paragraph", async () => {
    const cache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const latest = { markdown: "" };
    const initial = [
      "Opening paragraph.",
      "",
      "> [!NOTE]",
      "> Note body.",
      "",
      "> [!TIP]",
      "> Tip body.",
      "",
      "> [!IMPORTANT]",
      "> Important body.",
      "",
      "> [!WARNING]",
      "> Warning body.",
      "",
      "> [!CAUTION]",
      "> Caution body.",
      "",
    ].join("\n");

    const { container } = render(
      <QueryClientProvider client={cache}>
        <RefsProvider refs={{}}>
          <EvidencePeekProvider>
            <MarkdownEditor
              value={initial}
              onChange={(value) => { latest.markdown = value; }}
              onBlur={() => {}}
              onSource={() => {}}
              navigate={() => {}}
              resolveLink={(href) => libraryLink(href)}
            />
          </EvidencePeekProvider>
        </RefsProvider>
      </QueryClientProvider>,
    );

    await waitFor(() => expect(container.querySelector(".ProseMirror p")?.textContent).toBe("Opening paragraph."));
    const firstP = container.querySelector(".ProseMirror p")!;
    firstP.textContent = "Edited opening paragraph.";
    fireEvent.input(container.querySelector(".ProseMirror")!);
    await waitFor(() => expect(latest.markdown).toContain("Edited opening paragraph."));

    for (const kind of ["NOTE", "TIP", "IMPORTANT", "WARNING", "CAUTION"]) {
      expect(latest.markdown).toContain(`> [!${kind}]`);
      expect(latest.markdown).not.toContain(`\\[!${kind}]`);
    }
    cache.clear();
  });

  it("keeps the block actions menu mounted across editor mouseLeave so Duplicate and Delete work", async () => {
    const cache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const latest = { markdown: "" };
    const { container } = render(
      <QueryClientProvider client={cache}>
        <RefsProvider refs={{}}>
          <EvidencePeekProvider>
            <MarkdownEditor
              value={"First block\n\nSecond block\n"}
              onChange={(value) => { latest.markdown = value; }}
              onBlur={() => {}}
              onSource={() => {}}
              navigate={() => {}}
              resolveLink={(href) => libraryLink(href)}
            />
          </EvidencePeekProvider>
        </RefsProvider>
      </QueryClientProvider>,
    );

    await waitFor(() => expect(container.querySelectorAll(".ProseMirror > p")).toHaveLength(2));
    const editorHost = container.querySelector<HTMLElement>("[data-document-editor]")!;
    const blocks = container.querySelectorAll<HTMLElement>(".ProseMirror > p");
    vi.spyOn(editorHost, "getBoundingClientRect").mockReturnValue({ top: 0, left: 0, right: 800, bottom: 200, width: 800, height: 200, x: 0, y: 0, toJSON: () => ({}) });
    vi.spyOn(blocks[0], "getBoundingClientRect").mockReturnValue({ top: 10, left: 0, right: 800, bottom: 30, width: 800, height: 20, x: 0, y: 10, toJSON: () => ({}) });
    vi.spyOn(blocks[1], "getBoundingClientRect").mockReturnValue({ top: 50, left: 0, right: 800, bottom: 70, width: 800, height: 20, x: 0, y: 50, toJSON: () => ({}) });

    fireEvent.mouseMove(editorHost, { clientY: 20 });
    const actionsBtn = await screen.findByRole("button", { name: t("DocBlockActions") });
    fireEvent.pointerDown(actionsBtn);
    fireEvent.click(actionsBtn);
    const duplicateItem = await screen.findByRole("menuitem", { name: t("DocBlockDuplicate") });
    fireEvent.mouseLeave(editorHost);
    expect(screen.getByRole("menuitem", { name: t("DocBlockDuplicate") })).toBeTruthy();

    fireEvent.click(duplicateItem);
    await waitFor(() => expect(container.querySelectorAll(".ProseMirror > p")).toHaveLength(3));
    expect(latest.markdown).toContain("First block\n\nFirst block");

    const updatedBlocks = container.querySelectorAll<HTMLElement>(".ProseMirror > p");
    vi.spyOn(updatedBlocks[0], "getBoundingClientRect").mockReturnValue({ top: 10, left: 0, right: 800, bottom: 30, width: 800, height: 20, x: 0, y: 10, toJSON: () => ({}) });
    fireEvent.mouseMove(editorHost, { clientY: 20 });
    const actionsBtn2 = await screen.findByRole("button", { name: t("DocBlockActions") });
    fireEvent.pointerDown(actionsBtn2);
    fireEvent.click(actionsBtn2);
    const deleteItem = await screen.findByRole("menuitem", { name: t("DocBlockDelete") });
    fireEvent.mouseLeave(editorHost);
    fireEvent.click(deleteItem);
    await waitFor(() => expect(container.querySelectorAll(".ProseMirror > p")).toHaveLength(2));
    cache.clear();
  });

  it("keeps escaped callout literals inside fenced and indented code blocks intact while unescaping real callouts", () => {
    const sample = [
      "> \\[!NOTE]",
      "> Real note.",
      "",
      "```md",
      "> \\[!NOTE]",
      "> Literal backtick fence.",
      "```",
      "",
      "~~~md",
      "> \\[!WARNING]",
      "> Literal tilde fence.",
      "~~~",
      "",
      "    > \\[!TIP]",
      "",
      "> \\[!CAUTION]",
      "> Real caution.",
    ].join("\n");

    const result = unescapeGitHubCallouts(sample);
    expect(result).toContain("> [!NOTE]\n> Real note.");
    expect(result).toContain("```md\n> \\[!NOTE]\n> Literal backtick fence.\n```");
    expect(result).toContain("~~~md\n> \\[!WARNING]\n> Literal tilde fence.\n~~~");
    expect(result).toContain("    > \\[!TIP]");
    expect(result).toContain("> [!CAUTION]\n> Real caution.");
    expect(markdownRoundTrips("```md\n> \\[!NOTE]\n```\n")).toBe(true);
  });

  it("keeps scroll target when clicking a heading inside the narrow-viewport TOC popover without pulling focus back to the trigger", async () => {
    const scrolled: string[] = [];
    const originalScrollIntoView = HTMLElement.prototype.scrollIntoView;
    HTMLElement.prototype.scrollIntoView = function () {
      if (this.id) scrolled.push(this.id);
    };
    const cache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    try {
      const { container } = render(
        <QueryClientProvider client={cache}>
          <EvidencePeekProvider>
            <DocumentEditor
              initial={{
                id: "doc_toc_popover",
                path: "/Notes/PopoverTOC.md",
                kind: "document",
                etag: "e1",
                content: "# First Section\n\nBody.\n\n## Second Section\n\nMore body.\n",
              }}
              navigate={() => {}}
              renderHeader={() => <div data-testid="doc-header" />}
            />
          </EvidencePeekProvider>
        </QueryClientProvider>,
      );

      await waitFor(() => expect(container.querySelector("#doc-h-1")).not.toBeNull());
      const tocButton = screen.getByRole("button", { name: t("DocTableOfContents") });
      fireEvent.click(tocButton);
      const popoverLinks = await screen.findAllByRole("link", { name: "Second Section" });
      const popoverLink = popoverLinks.find((link) => !link.closest("[data-doc-toc]"))!;
      expect(popoverLink).toBeTruthy();

      fireEvent.click(popoverLink);
      await waitFor(() => expect(scrolled).toContain("doc-h-1"));
      expect(document.activeElement).not.toBe(tocButton);
    } finally {
      HTMLElement.prototype.scrollIntoView = originalScrollIntoView;
      cache.clear();
    }
  });

  it("mounts inline mention portal hosts with align-middle h-5 leading-none without baseline or top offset", async () => {
    const cache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    try {
      const { container } = render(
        <QueryClientProvider client={cache}>
          <EvidencePeekProvider>
            <DocumentEditor
              initial={{
                id: "doc_mention_align",
                path: "/Notes/MentionAlign.md",
                kind: "document",
                etag: "e1",
                content:
                  "参考 [规格](morning://files/doc_1) 与 [客户表](morning://files/tbl_1) 并联系 [林疏影](morning://channels/ch_1/contacts/u_1)。\n",
                links: [],
                refs: {
                  files: {
                    doc_1: { path: "/Notes/Spec.md", kind: "document" },
                    tbl_1: { path: "/Data/Customers.data", kind: "table" },
                  },
                  identities: {
                    "morning://channels/ch_1/contacts/u_1": {
                      kind: "contact",
                      name: "林疏影",
                      channelID: "ch_1",
                      sourceID: "u_1",
                    },
                  },
                },
              }}
              navigate={() => {}}
              renderHeader={() => <div data-testid="doc-header" />}
            />
          </EvidencePeekProvider>
        </QueryClientProvider>,
      );

      await waitFor(() => {
        expect(container.querySelectorAll("[data-mention-portal]").length).toBeGreaterThanOrEqual(3);
      });

      const portals = Array.from(container.querySelectorAll<HTMLElement>("[data-mention-portal]"));
      for (const portal of portals) {
        expect(portal.className).toContain("inline-flex");
        expect(portal.className).toContain("h-5");
        expect(portal.className).toContain("items-center");
        expect(portal.className).toContain("align-middle");
        expect(portal.className).toContain("leading-none");
        expect(portal.className).not.toContain("align-baseline");
        expect(portal.className).not.toContain("align-[-0.32em]");
        expect(portal.className).not.toContain("top-");
      }
      expect(container.querySelector('[data-mention-kind="file"]')).not.toBeNull();
      expect(container.querySelector('[data-mention-kind="identity"]')).not.toBeNull();
    } finally {
      cache.clear();
    }
  });

  it("linkifies bare view/library/upload morning:// URIs in MarkdownEditor and opens /files/ uploads natively without SPA navigate", async () => {
    const navigate = vi.fn();
    const openSpy = vi.spyOn(window, "open").mockImplementation(() => null);
    const cache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    try {
      const { container } = render(
        <QueryClientProvider client={cache}>
          <RefsProvider refs={{}}>
            <EvidencePeekProvider>
              <MarkdownEditor
                value={[
                  "Bare view morning://tables/tbl_1/views/v1 and path morning://library?path=%2FNotes%2FA.md",
                  "",
                  "Bare upload morning://uploads/file_bare and link [附件](morning://uploads/file_md)",
                ].join("\n")}
                onChange={() => {}}
                onBlur={() => {}}
                onSource={() => {}}
                navigate={navigate}
                resolveLink={(href) => libraryLink(href)}
              />
            </EvidencePeekProvider>
          </RefsProvider>
        </QueryClientProvider>,
      );

      await waitFor(() => {
        expect(container.querySelectorAll('a[data-bare-morning-uri="true"]').length).toBe(3);
      });

      const bareLinks = Array.from(container.querySelectorAll<HTMLAnchorElement>('a[data-bare-morning-uri="true"]'));
      expect(bareLinks.map((a) => a.getAttribute("href"))).toEqual([
        "/library?nodeID=tbl_1&view=v1",
        "/library?path=%2FNotes%2FA.md",
        "/files/file_bare",
      ]);

      fireEvent.click(bareLinks[0], { button: 0 });
      expect(navigate).toHaveBeenCalledWith("/library?nodeID=tbl_1&view=v1");

      fireEvent.click(bareLinks[2], { button: 0 });
      expect(openSpy).toHaveBeenCalledWith("/files/file_bare", "_blank", "noopener,noreferrer");
      expect(navigate).not.toHaveBeenCalledWith("/files/file_bare");

      const mdUploadLink = container.querySelector<HTMLAnchorElement>('a[data-document-link="morning://uploads/file_md"]');
      expect(mdUploadLink).not.toBeNull();
      fireEvent.click(mdUploadLink!, { button: 0, metaKey: true });
      expect(openSpy).toHaveBeenCalledWith("/files/file_md", "_blank", "noopener,noreferrer");
      expect(navigate).not.toHaveBeenCalledWith("/files/file_md");
    } finally {
      cache.clear();
    }
  });
});
