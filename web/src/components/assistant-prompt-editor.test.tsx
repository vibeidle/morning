// @vitest-environment jsdom
import { act, cleanup, fireEvent, render, screen } from "@testing-library/react";
import { createRef, useState } from "react";
import { afterEach, describe, expect, it, vi } from "vitest";
import {
  AssistantPromptEditor,
  parsePromptText,
  serializePromptDoc,
  type AssistantPromptEditorHandle,
  type PromptMentionMetadataLookup,
} from "@/components/assistant-prompt-editor";

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

describe("AssistantPromptEditor document serialization", () => {
  it("round-trips plain text, multiline breaks, contact/group morning:// mentions, and encoded library:// mentions losslessly", () => {
    const metadata: PromptMentionMetadataLookup = (uri) => {
      if (uri === "morning://channels/work/contacts/alice") {
        return { kind: "contact", avatarURL: "media://file_0000000000e008000000000001", channelID: "work", sourceID: "alice" };
      }
      if (uri === "library://Design/Overview") {
        return { kind: "directory" };
      }
      return undefined;
    };

    const samples = [
      "",
      "Hello world",
      "Line 1\nLine 2\n\nLine 4",
      "Check @[Alice Chen](morning://channels/work/contacts/alice) and @[Morning Design](morning://channels/work/groups/design) ",
      "Review @[Q4 Plan v2](library://Projects/Q4%20Plan%20%28v2%29.md) in @[Overview](library://Design/Overview)\nNext line with @[Metrics](library://KPIs/Weekly.data)",
      "Legacy historical mention @[Old Note](workspace://Archive/Old%20Note.md) parses cleanly",
      "Keep literal @[not a uri](https://example.com) and @plain untouched",
    ];

    for (const sample of samples) {
      const doc = parsePromptText(sample, metadata);
      expect(serializePromptDoc(doc)).toBe(sample);
    }

    const doc = parsePromptText(
      "Hi @[Alice Chen](morning://channels/work/contacts/alice) @[Overview](library://Design/Overview)",
      metadata,
    );
    const mentions: Array<{ kind: string; avatarURL: string; label: string; uri: string }> = [];
    doc.descendants((node) => {
      if (node.type.name === "mention") {
        mentions.push({
          kind: String(node.attrs.kind),
          avatarURL: String(node.attrs.avatarURL),
          label: String(node.attrs.label),
          uri: String(node.attrs.uri),
        });
      }
    });
    expect(mentions).toEqual([
      {
        kind: "contact",
        avatarURL: "media://file_0000000000e008000000000001",
        label: "Alice Chen",
        uri: "morning://channels/work/contacts/alice",
      },
      {
        kind: "directory",
        avatarURL: "",
        label: "Overview",
        uri: "library://Design/Overview",
      },
    ]);
  });
});

describe("AssistantPromptEditor interactive behavior", () => {
  it("renders inline avatar+nickname pills for contacts/groups and icon+title pills for Library nodes without showing raw URIs", () => {
    const metadata: PromptMentionMetadataLookup = (uri) => {
      if (uri === "morning://channels/work/contacts/alice") {
        return { avatarURL: "media://file_0000000000e008000000000001", channelID: "work", sourceID: "alice", kind: "contact" };
      }
      if (uri === "morning://channels/work/groups/design") {
        return { channelID: "work", sourceID: "design", kind: "group" };
      }
      if (uri === "library://Projects/Folder") {
        return { kind: "directory" };
      }
      if (uri === "library://Projects/Metrics.data") {
        return { kind: "table" };
      }
      if (uri === "library://Projects/Dashboard") {
        return { kind: "dashboard" };
      }
      return undefined;
    };

    const initial =
      "Ask @[Alice Chen](morning://channels/work/contacts/alice) in @[Morning Design](morning://channels/work/groups/design) about @[Q4 Plan v2](library://Projects/Q4%20Plan%20%28v2%29.md), @[Folder](library://Projects/Folder), @[Metrics](library://Projects/Metrics.data), and @[Overview](library://Projects/Dashboard)";

    render(
      <AssistantPromptEditor
        value={initial}
        onChange={() => {}}
        ariaLabel="Message"
        placeholder="Type a message"
        metadataLookup={metadata}
      />,
    );

    const textbox = screen.getByRole("textbox", { name: "Message" });
    expect(textbox.getAttribute("aria-multiline")).toBe("true");
    expect(textbox.textContent).not.toContain("morning://");
    expect(textbox.textContent).not.toContain("library://");

    const pills = textbox.querySelectorAll<HTMLElement>("[data-mention-pill]");
    expect(pills).toHaveLength(6);

    expect(pills[0].getAttribute("data-mention-kind")).toBe("contact");
    expect(pills[0].querySelector("[data-mention-label]")?.textContent).toBe("Alice Chen");
    expect(pills[0].querySelector("[data-mention-avatar]")?.className).toContain("size-4");
    const img = pills[0].querySelector("img");
    expect(img).toBeTruthy();
    expect(img?.getAttribute("src")).toBe("/files/file_0000000000e008000000000001");
    fireEvent.error(img!);
    expect(pills[0].querySelector("img")).toBeNull();
    expect(pills[0].querySelector("[data-mention-avatar]")?.textContent).toBe("AC");

    expect(pills[1].getAttribute("data-mention-kind")).toBe("group");
    expect(pills[1].querySelector("[data-mention-label]")?.textContent).toBe("Morning Design");
    expect(pills[1].querySelector("img")).toBeNull();
    expect(pills[1].querySelector("[data-mention-avatar]")?.className).toContain("size-4");
    expect(pills[1].querySelector("[data-mention-avatar]")?.textContent).toBe("MD");

    const libraryCases = [
      { pill: pills[2], kind: "document", label: "Q4 Plan v2" },
      { pill: pills[3], kind: "directory", label: "Folder" },
      { pill: pills[4], kind: "table", label: "Metrics" },
      { pill: pills[5], kind: "dashboard", label: "Overview" },
    ];
    for (const { pill, kind, label } of libraryCases) {
      expect(pill.getAttribute("data-mention-kind")).toBe(kind);
      const svg = pill.querySelector("svg");
      expect(svg).toBeTruthy();
      expect(svg?.getAttribute("class")).toContain("size-[13px]");
      expect(svg?.getAttribute("class")).not.toContain("size-3.5");
      expect(pill.querySelector("[data-mention-label]")?.textContent).toBe(label);
    }
  });

  it("deletes mention pills atomically with Backspace/Delete, steps across with ArrowLeft/ArrowRight, and supports Mod-z / Shift-Mod-z undo/redo", () => {
    const ref = createRef<AssistantPromptEditorHandle>();
    const values: string[] = [];

    function Harness() {
      const [value, setValue] = useState("Hi ");
      return (
        <AssistantPromptEditor
          ref={ref}
          value={value}
          onChange={(next) => {
            values.push(next);
            setValue(next);
          }}
          ariaLabel="Message"
          placeholder="Type"
        />
      );
    }

    render(<Harness />);
    const textbox = screen.getByRole("textbox", { name: "Message" });

    act(() => {
      ref.current!.setText("Hi @Al");
    });
    const trigger = ref.current!.getTrigger();
    expect(trigger).toMatchObject({ trigger: "@", query: "Al" });

    act(() => {
      ref.current!.replaceRangeWithMention(trigger!.pmFrom, trigger!.pmTo, {
        token: "@[Alice Chen](morning://channels/work/contacts/alice)",
        label: "Alice Chen",
        uri: "morning://channels/work/contacts/alice",
        kind: "contact",
        avatarURL: "",
        channelID: "work",
        sourceID: "alice",
      });
    });

    expect(textbox.querySelectorAll("[data-mention-pill]")).toHaveLength(1);
    expect(textbox.textContent).not.toContain("morning://");
    expect(values.at(-1)).toBe("Hi @[Alice Chen](morning://channels/work/contacts/alice) ");

    const afterSpace = ref.current!.getSelection();
    act(() => {
      ref.current!.setSelection(afterSpace.from - 1);
    });
    const rightAfterPill = ref.current!.getSelection().from;

    fireEvent.keyDown(textbox, { key: "ArrowLeft" });
    const rightBeforePill = ref.current!.getSelection().from;
    expect(rightBeforePill).toBe(rightAfterPill - 1);

    fireEvent.keyDown(textbox, { key: "ArrowRight" });
    expect(ref.current!.getSelection().from).toBe(rightAfterPill);

    fireEvent.keyDown(textbox, { key: "Backspace" });
    expect(textbox.querySelectorAll("[data-mention-pill]")).toHaveLength(0);
    expect(values.at(-1)).toBe("Hi  ");

    fireEvent.keyDown(textbox, { key: "z", metaKey: true });
    expect(textbox.querySelectorAll("[data-mention-pill]")).toHaveLength(1);
    expect(values.at(-1)).toBe("Hi @[Alice Chen](morning://channels/work/contacts/alice) ");

    fireEvent.keyDown(textbox, { key: "z", metaKey: true, shiftKey: true });
    expect(textbox.querySelectorAll("[data-mention-pill]")).toHaveLength(0);
    fireEvent.keyDown(textbox, { key: "z", metaKey: true });
    expect(textbox.querySelectorAll("[data-mention-pill]")).toHaveLength(1);

    act(() => {
      ref.current!.setSelection(rightBeforePill);
    });
    fireEvent.keyDown(textbox, { key: "Delete" });
    expect(textbox.querySelectorAll("[data-mention-pill]")).toHaveLength(0);
    expect(values.at(-1)).toBe("Hi  ");
  });

  it("serializes canonical Markdown on copy and parses pasted canonical mentions back into inline pills while forwarding file paste", () => {
    const ref = createRef<AssistantPromptEditorHandle>();
    const onPaste = vi.fn();
    let latest = "";

    function Harness() {
      const [value, setValue] = useState("");
      return (
        <AssistantPromptEditor
          ref={ref}
          value={value}
          onChange={(next) => {
            latest = next;
            setValue(next);
          }}
          onPaste={onPaste}
          ariaLabel="Message"
          placeholder="Type"
        />
      );
    }

    render(<Harness />);
    const textbox = screen.getByRole("textbox", { name: "Message" });

    const pastedMarkdown =
      "Check @[Alice Chen](morning://channels/work/contacts/alice) and @[Q4 Plan v2](library://Projects/Q4%20Plan%20%28v2%29.md)";
    const textPaste = new Event("paste", { bubbles: true, cancelable: true });
    Object.defineProperty(textPaste, "clipboardData", {
      value: {
        files: [],
        getData: (type: string) => (type === "text/plain" ? pastedMarkdown : ""),
      },
    });
    fireEvent(textbox, textPaste);

    expect(textbox.querySelectorAll("[data-mention-pill]")).toHaveLength(2);
    expect(textbox.textContent).not.toContain("morning://");
    expect(textbox.textContent).not.toContain("library://");
    expect(latest).toBe(pastedMarkdown);
    expect(ref.current!.getClipboardText()).toBe(pastedMarkdown);

    const docEnd = ref.current!.getSelection().to;
    act(() => {
      ref.current!.setSelection(1, docEnd);
    });
    const copied: Record<string, string> = {};
    const copyEvent = new Event("copy", { bubbles: true, cancelable: true });
    Object.defineProperty(copyEvent, "clipboardData", {
      value: {
        clearData: vi.fn(),
        setData: (type: string, data: string) => {
          copied[type] = data;
        },
        getData: (type: string) => copied[type] ?? "",
      },
    });
    fireEvent(textbox, copyEvent);
    expect(copyEvent.defaultPrevented).toBe(true);
    expect(copied["text/plain"]).toBe(pastedMarkdown);

    act(() => {
      ref.current!.setText("");
    });
    expect(textbox.querySelectorAll("[data-mention-pill]")).toHaveLength(0);
    const repaste = new Event("paste", { bubbles: true, cancelable: true });
    Object.defineProperty(repaste, "clipboardData", {
      value: {
        files: [],
        getData: (type: string) => (type === "text/plain" ? copied["text/plain"] : ""),
      },
    });
    fireEvent(textbox, repaste);
    expect(textbox.querySelectorAll("[data-mention-pill]")).toHaveLength(2);
    expect(latest).toBe(pastedMarkdown);

    const file = new File(["img"], "shot.png", { type: "image/png" });
    const filePaste = new Event("paste", { bubbles: true, cancelable: true });
    Object.defineProperty(filePaste, "clipboardData", {
      value: {
        files: [file],
        getData: () => "",
      },
    });
    fireEvent(textbox, filePaste);
    expect(onPaste).toHaveBeenCalledTimes(1);
    expect(latest).toBe(pastedMarkdown);
  });

  it("does not swallow text after an unclosed @[ opener before a valid mention (M2)", () => {
    const ref = createRef<AssistantPromptEditorHandle>();
    let latest = "";

    function Harness() {
      const [value, setValue] = useState("");
      return (
        <AssistantPromptEditor
          ref={ref}
          value={value}
          onChange={(next) => {
            latest = next;
            setValue(next);
          }}
          ariaLabel="Message"
          placeholder="Type"
        />
      );
    }

    render(<Harness />);
    const textbox = screen.getByRole("textbox", { name: "Message" });

    const mixed = "prefix @[unfinished then @[Alice](morning://channels/work/contacts/alice)";
    const pasteEv = new Event("paste", { bubbles: true, cancelable: true });
    Object.defineProperty(pasteEv, "clipboardData", {
      value: {
        files: [],
        getData: (type: string) => (type === "text/plain" ? mixed : ""),
      },
    });
    fireEvent(textbox, pasteEv);

    const pills = textbox.querySelectorAll<HTMLElement>("[data-mention-pill]");
    expect(pills).toHaveLength(1);
    expect(pills[0].querySelector("[data-mention-label]")?.textContent).toBe("Alice");
    expect(latest).toBe(mixed);

    fireEvent.keyDown(textbox, { key: "Backspace" });
    expect(textbox.querySelectorAll("[data-mention-pill]")).toHaveLength(0);
    expect(latest).toBe("prefix @[unfinished then ");

    const complex =
      "@[Alice](morning://channels/work/contacts/alice)@[Bob](morning://channels/work/contacts/bob)\n@[unfinished\n@[Q4 Plan v2](library://Projects/Q4%20Plan%20%28v2%29.md)";
    act(() => {
      ref.current!.setText(complex);
    });
    const complexPills = textbox.querySelectorAll<HTMLElement>("[data-mention-pill]");
    expect(complexPills).toHaveLength(3);
    expect(Array.from(complexPills).map((p) => p.querySelector("[data-mention-label]")?.textContent)).toEqual([
      "Alice",
      "Bob",
      "Q4 Plan v2",
    ]);
    expect(latest).toBe(complex);
  });

  it("never splits paragraph on keyCode 229 Enter and preserves Shift+Enter newline (M3)", () => {
    const ref = createRef<AssistantPromptEditorHandle>();
    let latest = "文字";

    function Harness() {
      const [value, setValue] = useState("文字");
      return (
        <AssistantPromptEditor
          ref={ref}
          value={value}
          onChange={(next) => {
            latest = next;
            setValue(next);
          }}
          ariaLabel="Message"
          placeholder="Type"
        />
      );
    }

    render(<Harness />);
    const textbox = screen.getByRole("textbox", { name: "Message" });

    act(() => {
      ref.current!.setSelection(3);
    });
    const imeEndEnter = new KeyboardEvent("keydown", { key: "Enter", keyCode: 229, bubbles: true, cancelable: true });
    fireEvent(textbox, imeEndEnter);
    expect(imeEndEnter.defaultPrevented).toBe(false);
    expect(textbox.querySelectorAll("p")).toHaveLength(1);
    expect(textbox.textContent).toBe("文字");
    expect(latest).toBe("文字");

    act(() => {
      ref.current!.setText("Hi");
    });
    act(() => {
      ref.current!.setSelection(2);
    });
    const imeMidEnter = new KeyboardEvent("keydown", { key: "Enter", keyCode: 229, bubbles: true, cancelable: true });
    fireEvent(textbox, imeMidEnter);
    expect(imeMidEnter.defaultPrevented).toBe(false);
    expect(textbox.querySelectorAll("p")).toHaveLength(1);
    expect(textbox.textContent).toBe("Hi");
    expect(latest).toBe("Hi");

    fireEvent.keyDown(textbox, { key: "Enter", shiftKey: true });
    expect(textbox.querySelectorAll("p")).toHaveLength(2);
    expect(latest).toBe("H\ni");
  });

  it("reconciles IME compositionend without overwriting newer committed text, while restoring failed draft when no new input was typed (M1)", async () => {
    const ref = createRef<AssistantPromptEditorHandle>();
    let setExternal!: (updater: string | ((prev: string) => string)) => void;
    let currentValue = "";

    function Harness() {
      const [value, setValue] = useState("");
      setExternal = setValue;
      currentValue = value;
      return (
        <AssistantPromptEditor
          ref={ref}
          value={value}
          onChange={setValue}
          ariaLabel="Message"
          placeholder="Type"
        />
      );
    }

    render(<Harness />);
    const textbox = screen.getByRole("textbox", { name: "Message" });

    fireEvent(textbox, new Event("compositionstart", { bubbles: true }));
    act(() => {
      setExternal((prev) => prev || "old failed request");
    });
    expect(textbox.textContent).toBe("");

    await act(async () => {
      const p = textbox.querySelector("p")!;
      p.textContent = "新的";
      const sel = window.getSelection();
      if (sel && p.firstChild) {
        const range = document.createRange();
        range.setStart(p.firstChild, 2);
        range.collapse(true);
        sel.removeAllRanges();
        sel.addRange(range);
      }
      fireEvent(textbox, new Event("compositionend", { bubbles: true }));
      await new Promise((r) => setTimeout(r, 70));
    });

    expect(textbox.textContent).toBe("新的");
    expect(currentValue).toBe("新的");

    act(() => {
      setExternal("");
    });
    expect(textbox.textContent).toBe("");

    fireEvent(textbox, new Event("compositionstart", { bubbles: true }));
    act(() => {
      setExternal((prev) => prev || "old failed request");
    });
    expect(textbox.textContent).toBe("");

    await act(async () => {
      fireEvent(textbox, new Event("compositionend", { bubbles: true }));
      await new Promise((r) => setTimeout(r, 70));
    });

    expect(textbox.textContent).toBe("old failed request");
    expect(currentValue).toBe("old failed request");
  });

  it("never overwrites the ProseMirror document from external props while composing and supports Shift+Enter newline", async () => {
    const ref = createRef<AssistantPromptEditorHandle>();
    let latest = "nihao";

    const { rerender } = render(
      <AssistantPromptEditor
        ref={ref}
        value="nihao"
        onChange={(next) => {
          latest = next;
        }}
        ariaLabel="Message"
        placeholder="Type"
      />,
    );

    const textbox = screen.getByRole("textbox", { name: "Message" });
    fireEvent(textbox, new Event("compositionstart", { bubbles: true }));

    rerender(
      <AssistantPromptEditor
        ref={ref}
        value="stale-external"
        onChange={(next) => {
          latest = next;
        }}
        ariaLabel="Message"
        placeholder="Type"
      />,
    );
    expect(textbox.textContent).toBe("nihao");

    fireEvent(textbox, new Event("compositionend", { bubbles: true }));

    act(() => {
      ref.current!.setText("Line 1");
    });
    fireEvent.keyDown(textbox, { key: "Enter", shiftKey: true });
    expect(latest).toBe("Line 1\n");
  });
});
