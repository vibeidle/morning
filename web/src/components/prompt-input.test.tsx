// @vitest-environment jsdom
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { useState } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { PromptInput } from "@/components/prompt-input";
import { client, type Bot, type Skill } from "@/lib/api";
import { meKey } from "@/lib/auth";
import { parsePromptSegments } from "@/lib/prompt-mentions";
import { chooseLocale } from "@/locales/locale-state";
import { setPromptEditorText } from "@/test/prompt-editor";

const ok = (data: unknown) => ({ data: { code: "ok", data }, response: new Response(null) });

vi.hoisted(() => {
  globalThis.ResizeObserver = class {
    observe() {}
    unobserve() {}
    disconnect() {}
  } as never;
  if (!Element.prototype.scrollIntoView) {
    Element.prototype.scrollIntoView = () => {};
  }
});

beforeEach(() => chooseLocale("zh-Hans"));
afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

function renderControlledPromptInput({
  initialValue = "",
  admin = true,
  autoFocus = false,
  ariaDescribedBy,
  ariaInvalid,
  onChangeSpy,
}: {
  initialValue?: string;
  admin?: boolean;
  autoFocus?: boolean;
  ariaDescribedBy?: string;
  ariaInvalid?: boolean;
  onChangeSpy?: (next: string) => void;
} = {}) {
  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  if (admin) {
    query.setQueryData(meKey, { subject: "local-admin", kind: "admin", admin: true });
  }
  const latest = { value: initialValue };
  function Harness() {
    const [val, setVal] = useState(initialValue);
    return (
      <QueryClientProvider client={query}>
        <PromptInput
          id="prompt-test-id"
          ariaLabel="指令输入"
          placeholder="输入指令"
          value={val}
          autoFocus={autoFocus}
          aria-describedby={ariaDescribedBy}
          aria-invalid={ariaInvalid}
          onChange={(next) => {
            latest.value = next;
            onChangeSpy?.(next);
            setVal(next);
          }}
        />
      </QueryClientProvider>
    );
  }
  const view = render(<Harness />);
  return { ...view, query, latest };
}

describe("PromptInput", () => {
  it("opens / and @ menus downward (top-full), supports mouse and ArrowDown+Enter selection, strips Bot brackets, closes on Esc, and forwards ARIA attributes", async () => {
    const bots: Bot[] = [
      {
        id: "bot_cs",
        slug: "客户支持",
        name: "客户支持",
        description: "负责日常客户咨询",
        avatar: "",
        enabled: true,
        model: "",
        soulPath: "/bots/客户支持/SOUL",
        automationCount: 1,
        createdAt: "2026-12-20T00:00:00Z",
        updatedAt: "2026-12-20T00:00:00Z",
      },
      {
        id: "bot_east",
        slug: "客服-华东",
        name: "客服[华东]",
        description: "负责华东大区重点客户，参考 @[客户手册](workspace://topic/客户手册)",
        avatar: "",
        enabled: true,
        model: "",
        soulPath: "/bots/客服-华东/SOUL",
        automationCount: 1,
        createdAt: "2026-12-20T00:00:00Z",
        updatedAt: "2026-12-20T00:00:00Z",
      },
    ];
    const skills: Skill[] = [
      {
        id: "acme.triage",
        name: "工单分诊",
        description: "按紧急程度分类",
        content: "TRIAGE_BODY",
        source: "plugin",
        disabled: false,
        overridden: false,
        readOnly: true,
      },
      {
        id: "disabled-sk",
        name: "停用技能",
        description: "不应出现",
        content: "DISABLED",
        source: "user",
        disabled: true,
        overridden: false,
        readOnly: false,
      },
    ];
    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/skills") return ok({ items: skills, pagination: {} });
      if (path === "/api/v1/bots") return ok({ items: bots });
      if (path === "/api/v1/directory") {
        return ok({
          items: [
            {
              kind: "contact",
              identityURI: "morning://channels/ch_1/contacts/c_alice",
              channelID: "ch_1",
              channelType: "discord",
              sourceID: "c_alice",
              name: "Alice",
              refCount: 1,
              orphaned: false,
            },
          ],
        });
      }
      if (path === "/api/v1/workspace/nodes") {
        return ok([{ id: "node_1", name: "客服规程", path: "/规程/客服规程", kind: "document" }]);
      }
      return ok({ items: [] });
    }) as never);

    const { latest } = renderControlledPromptInput({
      ariaDescribedBy: "prompt-hint prompt-error",
      ariaInvalid: true,
    });

    const editor = await screen.findByRole("textbox", { name: "指令输入" });
    expect(editor.getAttribute("aria-describedby")).toBe("prompt-hint prompt-error");
    expect(editor.getAttribute("aria-invalid")).toBe("true");

    await setPromptEditorText(editor, "/ac");
    const slashListbox = await screen.findByRole("listbox", { name: "技能" });
    expect(slashListbox.getAttribute("data-placement")).toBe("bottom");
    expect(slashListbox.className).toContain("top-full");
    expect(slashListbox.className).not.toContain("bottom-full");
    expect(within(slashListbox).getByRole("option", { name: /工单分诊/ })).toBeTruthy();
    expect(within(slashListbox).queryByRole("option", { name: /停用技能/ })).toBeNull();
    fireEvent.click(within(slashListbox).getByRole("option", { name: /工单分诊/ }));
    await waitFor(() => expect(latest.value).toBe("/acme.triage "));

    await setPromptEditorText(editor, "先让 @");
    const atListbox = await screen.findByRole("listbox", { name: "引用补全" });
    expect(atListbox.getAttribute("data-placement")).toBe("bottom");
    expect(atListbox.className).toContain("top-full");
    expect(atListbox.className).not.toContain("bottom-full");
    const options = within(atListbox).getAllByRole("option");
    expect(options[0].textContent).toContain("客户支持");
    expect(options[1].textContent).toContain("客服[华东]");
    expect(options[1].textContent).toContain("负责华东大区重点客户，参考 @客户手册");
    expect(options[1].textContent).not.toContain("workspace://");
    expect(options[2].textContent).toContain("Alice");

    fireEvent.keyDown(editor, { key: "ArrowDown" });
    expect(options[1].getAttribute("aria-selected")).toBe("true");
    fireEvent.keyDown(editor, { key: "Enter" });
    await waitFor(() => expect(latest.value).toBe("先让 @[客服华东](morning://bots/bot_east) "));

    const parsed = parsePromptSegments(latest.value);
    const botSegments = parsed.filter((s) => s.type === "mention" && s.attrs.kind === "bot");
    expect(botSegments).toHaveLength(1);
    if (botSegments[0]?.type === "mention") {
      expect(botSegments[0].attrs.label).toBe("客服华东");
      expect(botSegments[0].attrs.sourceID).toBe("bot_east");
    }

    await setPromptEditorText(editor, "测试 @");
    await screen.findByRole("listbox", { name: "引用补全" });
    fireEvent.keyDown(editor, { key: "Escape" });
    await waitFor(() => expect(screen.queryByRole("listbox")).toBeNull());
  });

  it("emits verbatim multiline Markdown via onChange when pasted into an empty auto-focused editor and supports Enter newlines", async () => {
    const markdown = [
      "# 客户支持 SOUL",
      "",
      "- 遵循 /review-skill",
      "- 咨询 @[客服华东](morning://bots/bot_east)",
      "",
      "```ts",
      "const ignored = '/not-a-skill';",
      "```",
    ].join("\n");

    const emitted: string[] = [];
    const { latest } = renderControlledPromptInput({
      initialValue: "",
      autoFocus: true,
      onChangeSpy: (next) => emitted.push(next),
    });

    const editor = await screen.findByRole("textbox", { name: "指令输入" });
    await waitFor(() => expect(document.activeElement).toBe(editor));
    expect(emitted).toHaveLength(0);

    const pasteEvent = new Event("paste", { bubbles: true, cancelable: true }) as ClipboardEvent;
    Object.defineProperty(pasteEvent, "clipboardData", {
      value: {
        files: [],
        getData: (type: string) => (type === "text/plain" ? markdown : ""),
      },
    });
    fireEvent(editor, pasteEvent);

    await waitFor(() => expect(emitted.length).toBeGreaterThanOrEqual(1));
    expect(emitted[emitted.length - 1]).toBe(markdown);
    expect(latest.value).toBe(markdown);
    expect(latest.value).toContain("\n\n");

    fireEvent.keyDown(editor, { key: "Enter" });
    await waitFor(() => expect(latest.value).toBe(`${markdown}\n`));
  });

  it("anchors the autocomplete menu to caret coords in tall editors and flips above the caret near the viewport bottom", async () => {
    const skills: Skill[] = [
      {
        id: "review",
        name: "代码审查",
        description: "逐项检查 PR",
        content: "REVIEW_BODY",
        source: "user",
        disabled: false,
        overridden: false,
        readOnly: false,
      },
      {
        id: "extra",
        name: "额外校验",
        description: "补充边缘检查",
        content: "EXTRA_BODY",
        source: "user",
        disabled: false,
        overridden: false,
        readOnly: false,
      },
    ];
    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/skills") return ok({ items: skills, pagination: {} });
      return ok({ items: [] });
    }) as never);

    const scrollIntoViewSpy = vi.spyOn(Element.prototype, "scrollIntoView");
    const originalInnerHeight = window.innerHeight;
    let caretRect = { top: 48, bottom: 68, left: 52, right: 60, width: 8, height: 20 };
    const makeRectList = (rect: typeof caretRect): DOMRectList => {
      const domRect = { ...rect, x: rect.left, y: rect.top, toJSON: () => rect } as DOMRect;
      return {
        0: domRect,
        length: 1,
        item: (index: number) => (index === 0 ? domRect : null),
        [Symbol.iterator]: function* () {
          yield domRect;
        },
      } as DOMRectList;
    };
    const originalGetClientRects = Range.prototype.getClientRects;
    Range.prototype.getClientRects = function () {
      return makeRectList(caretRect);
    };

    try {
      Object.defineProperty(window, "innerHeight", { configurable: true, value: 940 });
      const { container, latest } = renderControlledPromptInput();
      const wrapper = container.querySelector("[data-prompt-input]") as HTMLDivElement;
      vi.spyOn(wrapper, "getBoundingClientRect").mockReturnValue({
        top: 20,
        bottom: 1220,
        left: 40,
        right: 840,
        width: 800,
        height: 1200,
        x: 40,
        y: 20,
        toJSON: () => ({}),
      });

      const editor = await screen.findByRole("textbox", { name: "指令输入" });
      await setPromptEditorText(editor, "/e");

      const topLineListbox = await screen.findByRole("listbox", { name: "技能" });
      await waitFor(() => {
        expect(topLineListbox.getAttribute("data-placement")).toBe("bottom");
        expect(topLineListbox.style.top).toBe("54px");
        expect(topLineListbox.style.bottom).toBe("auto");
      });
      expect(topLineListbox.className).not.toContain("top-full");
      expect(topLineListbox.className).not.toContain("bottom-full");

      fireEvent.keyDown(editor, { key: "ArrowDown" });
      expect(scrollIntoViewSpy).not.toHaveBeenCalled();
      fireEvent.keyDown(editor, { key: "Enter" });
      await waitFor(() => expect(latest.value).toBe("/extra "));

      caretRect = { top: 860, bottom: 880, left: 52, right: 60, width: 8, height: 20 };
      await setPromptEditorText(editor, "/e");

      const bottomLineListbox = await screen.findByRole("listbox", { name: "技能" });
      await waitFor(() => {
        expect(bottomLineListbox.getAttribute("data-placement")).toBe("top");
        expect(bottomLineListbox.style.bottom).toBe("366px");
        expect(bottomLineListbox.style.top).toBe("auto");
      });
      expect(bottomLineListbox.className).not.toContain("top-full");
      expect(bottomLineListbox.className).not.toContain("bottom-full");
    } finally {
      Range.prototype.getClientRects = originalGetClientRects;
      Object.defineProperty(window, "innerHeight", { configurable: true, value: originalInnerHeight });
    }
  });

  it("renders formatted plain text and placeholder immediately inside the Suspense fallback while the editor chunk is pending", async () => {
    vi.resetModules();
    vi.doMock("@/components/assistant-prompt-editor", () => new Promise(() => {}));
    try {
      const { PromptInput: SuspendedPromptInput } = await import("@/components/prompt-input");
      const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
      const rawValue = "依据 @[客户手册](workspace://topic/客户手册)\n\n咨询 @[客服华东](morning://bots/bot_east)";

      const { container, rerender } = render(
        <QueryClientProvider client={query}>
          <SuspendedPromptInput
            ariaLabel="指令输入"
            placeholder="请输入指令"
            value={rawValue}
            onChange={() => {}}
          />
        </QueryClientProvider>,
      );

      const fallback = container.querySelector<HTMLElement>("[data-prompt-input-fallback]");
      expect(fallback).not.toBeNull();
      expect(fallback?.textContent).toBe("依据 @客户手册\n\n咨询 @客服华东");
      expect(fallback?.textContent).not.toContain("workspace://");
      expect(fallback?.textContent).not.toContain("morning://");
      expect(fallback?.className).toContain("whitespace-pre-wrap");

      rerender(
        <QueryClientProvider client={query}>
          <SuspendedPromptInput
            ariaLabel="指令输入"
            placeholder="请输入指令"
            value=""
            onChange={() => {}}
          />
        </QueryClientProvider>,
      );
      expect(container.querySelector("[data-prompt-input-fallback]")?.textContent).toBe("请输入指令");
    } finally {
      vi.doUnmock("@/components/assistant-prompt-editor");
      vi.resetModules();
    }
  });
});
