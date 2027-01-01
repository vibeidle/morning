// @vitest-environment jsdom
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { createMemoryHistory, createRootRoute, createRoute, createRouter, RouterProvider } from "@tanstack/react-router";
import { act, cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { useRef } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { AssistantPromptEditor, type AssistantPromptEditorHandle } from "@/components/assistant-prompt-editor";
import { UserBubble } from "@/components/assistant-turn";
import { BotAvatar } from "@/components/bots/bot-avatar";
import { BotAvatarPicker } from "@/components/bots/bot-avatar-picker";
import { autocompleteMentionAttrs } from "@/components/composer-autocomplete";
import { PluginBotAvatar } from "@/components/plugins/plugin-ui-meta";
import { PromptInput } from "@/components/prompt-input";
import { client } from "@/lib/api";
import {
  BOT_AVATAR_COLORS,
  BOT_AVATAR_MASCOTS,
  defaultBotAvatarPreset,
  formatBotAvatarPreset,
  parseBotAvatarPreset,
  resolveBotAvatar,
} from "@/lib/bot-avatar";
import {
  BOT_AVATAR_PILL_VIEWBOX,
  BOT_AVATAR_SHAPES,
  BOT_AVATAR_VIEWBOX,
  BOT_AVATAR_XS_VIEWBOX,
} from "@/lib/bot-avatar-shapes";
import { botKeys } from "@/lib/bots";
import { parsePromptSegments } from "@/lib/prompt-mentions";
import { chooseLocale } from "@/locales/locale-state";

describe("BotAvatar & BotAvatarPicker", () => {
  beforeEach(() => chooseLocale("en"));
  afterEach(() => {
    cleanup();
    chooseLocale("");
    vi.restoreAllMocks();
  });

  it("exposes append-only 16 mascots and 10 colors with deterministic FNV-1a(id) stability across renames", () => {
    expect(BOT_AVATAR_MASCOTS).toEqual([
      "fox", "cat", "bear", "rabbit", "dog", "koala", "penguin", "duck",
      "owl", "frog", "octopus", "ghost", "cloud", "sun", "mushroom", "robot",
    ]);
    expect(BOT_AVATAR_COLORS).toEqual([
      "sand", "peach", "rose", "lavender", "sky", "teal", "mint", "slate", "cocoa", "charcoal",
    ]);

    expect(parseBotAvatarPreset("preset:fox/sky")).toEqual({ mascot: "fox", color: "sky" });
    expect(parseBotAvatarPreset("preset:unknown/sky")).toBeNull();
    expect(parseBotAvatarPreset("preset:fox/neon")).toBeNull();
    expect(parseBotAvatarPreset("https://example.com/a.png")).toBeNull();

    const beforeRename = resolveBotAvatar({ id: "bot_01abc", name: "Weekly Report" });
    const afterRename = resolveBotAvatar({ id: "bot_01abc", name: "Totally Different Name" });
    expect(beforeRename).toEqual(afterRename);
    expect(beforeRename).toEqual({ kind: "preset", preset: { mascot: "owl", color: "rose" } });
    expect(resolveBotAvatar({ id: "bot_east" })).toEqual({ kind: "preset", preset: { mascot: "mushroom", color: "sand" } });
    expect(defaultBotAvatarPreset("bot_east")).toEqual({ mascot: "mushroom", color: "sand" });

    let totalShapes = 0;
    for (const mascot of BOT_AVATAR_MASCOTS) {
      const shapes = BOT_AVATAR_SHAPES[mascot];
      expect(shapes.length).toBeGreaterThan(0);
      totalShapes += shapes.length;
      for (const shape of shapes) {
        expect(shape.tag === "path" || shape.tag === "rect").toBe(true);
      }
    }
    expect(totalShapes).toBe(108);
  });

  it("renders Style D SVG presets across all 4 size tiers with integer-grid viewBoxes, disabled grayscale state, and external URL fallback", () => {
    const view = render(
      <div>
        <BotAvatar id="bot_1" name="Fox" avatar="preset:fox/sky" size="xs" />
        <BotAvatar id="bot_2" name="Cat" avatar="preset:cat/lavender" size="sm" />
        <BotAvatar id="bot_3" name="Bear" avatar="preset:bear/mint" size="md" />
        <BotAvatar id="bot_4" name="Owl" avatar="preset:owl/peach" size="lg" disabled />
        <BotAvatar id="bot_5" name="Ext" avatar="https://example.test/avatar.png" size="md" />
        <PluginBotAvatar id="bot_6" name="Plugin Bot" avatar="preset:robot/sand" />
      </div>,
    );

    const xs = view.container.querySelector<HTMLElement>('[data-bot-avatar="Fox"]')!;
    expect(xs.className).toContain("size-[18px]");
    expect(xs.className).toContain("rounded-[5px]");
    expect(xs.className).toContain("overflow-hidden");
    expect(xs.getAttribute("data-bot-avatar-preset")).toBe("fox/sky");
    expect(xs.getAttribute("data-bot-avatar-bg")).toBe("sky");
    expect(xs.hasAttribute("data-bot-avatar-detail")).toBe(false);
    expect(xs.querySelector("svg")?.getAttribute("viewBox")).toBe(BOT_AVATAR_XS_VIEWBOX);
    expect(xs.querySelector("svg")?.getAttribute("viewBox")).toBe("1 1 18 18");
    expect(xs.querySelector("feGaussianBlur")).toBeNull();

    const sm = view.container.querySelector<HTMLElement>('[data-bot-avatar="Cat"]')!;
    expect(sm.className).toContain("size-5");
    expect(sm.className).toContain("rounded-[5px]");
    expect(sm.hasAttribute("data-bot-avatar-detail")).toBe(false);
    expect(sm.querySelector("svg")?.getAttribute("viewBox")).toBe(BOT_AVATAR_VIEWBOX);
    expect(sm.querySelector("svg")?.getAttribute("viewBox")).toBe("0 0 20 20");

    const md = view.container.querySelector<HTMLElement>('[data-bot-avatar="Bear"]')!;
    expect(md.className).toContain("size-7");
    expect(md.className).toContain("rounded-[7px]");
    expect(md.hasAttribute("data-bot-avatar-detail")).toBe(false);
    expect(md.querySelector("svg")?.getAttribute("viewBox")).toBe("0 0 20 20");

    const lg = view.container.querySelector<HTMLElement>('[data-bot-avatar="Owl"]')!;
    expect(lg.className).toContain("size-[52px]");
    expect(lg.className).toContain("rounded-[14px]");
    expect(lg.className).toContain("grayscale");
    expect(lg.className).toContain("opacity-50");
    expect(lg.querySelector("svg")?.getAttribute("viewBox")).toBe("0 0 20 20");

    const ext = view.container.querySelector<HTMLElement>('[data-bot-avatar="Ext"]')!;
    const img = ext.querySelector("img");
    expect(img).not.toBeNull();
    expect(img?.getAttribute("src")).toBe("https://example.test/avatar.png");
    fireEvent.error(img!);
    expect(ext.querySelector("img")).toBeNull();
    expect(ext.querySelector("svg")).not.toBeNull();

    const plugin = view.container.querySelector<HTMLElement>('[data-bot-avatar="Plugin Bot"]')!;
    expect(plugin.getAttribute("data-bot-avatar-preset")).toBe("robot/sand");
    expect(plugin.querySelector("svg")?.getAttribute("viewBox")).toBe("0 0 20 20");
  });

  it("opens BotAvatarPicker popover and lets user pick mascot, background color, or randomize", async () => {
    const onChange = vi.fn();
    render(
      <BotAvatarPicker
        id="bot_pick"
        name="Helper"
        value={formatBotAvatarPreset({ mascot: "fox", color: "sky" })}
        onChange={onChange}
      />,
    );

    const trigger = screen.getByRole("button", { name: /Change avatar/i });
    fireEvent.click(trigger);

    const owlBtn = await screen.findByRole("button", { name: "Owl" });
    fireEvent.click(owlBtn);
    expect(onChange).toHaveBeenCalledWith("preset:owl/sky");

    const roseBtn = screen.getByRole("button", { name: "Rose" });
    fireEvent.click(roseBtn);
    expect(onChange).toHaveBeenCalledWith("preset:fox/rose");

    const randomBtn = screen.getByRole("button", { name: /Random/i });
    fireEvent.click(randomBtn);
    const lastCall = onChange.mock.calls.at(-1)?.[0] as string;
    expect(parseBotAvatarPreset(lastCall)).not.toBeNull();
  });

  it("M5: renders cartoon SVG preset avatar inside ProseMirror @Bot mention pill without initial letter badge", () => {
    const attrs = autocompleteMentionAttrs({
      kind: "bot",
      key: "bot:bot_owl",
      bot: {
        id: "bot_owl",
        slug: "owl",
        name: "巡检助手",
        avatar: "preset:owl/mint",
        enabled: true,
        createdAt: "",
        updatedAt: "",
      },
    });
    expect(attrs?.avatarURL).toBe("preset:owl/mint");

    function Harness() {
      const ref = useRef<AssistantPromptEditorHandle | null>(null);
      return (
        <div>
          <AssistantPromptEditor
            ref={ref}
            value=""
            onChange={() => {}}
            ariaLabel="Prompt"
            placeholder="Ask"
          />
          <button
            type="button"
            onClick={() => {
              if (attrs) ref.current?.replaceRangeWithMention(1, 1, attrs);
            }}
          >
            InsertBot
          </button>
        </div>
      );
    }

    const view = render(<Harness />);
    fireEvent.click(screen.getByRole("button", { name: "InsertBot" }));

    const avatar = view.container.querySelector<HTMLElement>('[data-mention-pill][data-mention-kind="bot"] [data-mention-avatar]');
    expect(avatar).not.toBeNull();
    expect(avatar?.getAttribute("data-bot-avatar-preset")).toBe("owl/mint");
    expect(avatar?.getAttribute("data-bot-avatar-bg")).toBe("mint");
    expect(avatar?.hasAttribute("data-bot-avatar-detail")).toBe(false);
    expect(avatar?.querySelector("svg")?.getAttribute("viewBox")).toBe(BOT_AVATAR_PILL_VIEWBOX);
    expect(avatar?.querySelector("svg")?.getAttribute("viewBox")).toBe("2 2 16 16");
    expect(avatar?.textContent).toBe("");
  });

  it("M5 follow-up: preserves preset avatarURL when parsing or pasting @Bot tokens via bots cache metadataLookup", async () => {
    const token = "@[巡检助手](morning://bots/bot_east)";
    const parsed = parsePromptSegments(token, (uri) =>
      uri === "morning://bots/bot_east" ? { kind: "bot", label: "巡检助手", avatarURL: "preset:owl/mint", sourceID: "bot_east" } : undefined,
    );
    expect(parsed).toHaveLength(1);
    expect(parsed[0].type).toBe("mention");
    if (parsed[0].type === "mention") {
      expect(parsed[0].attrs.avatarURL).toBe("preset:owl/mint");
    }

    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    queryClient.setQueryData(botKeys.list(), [
      {
        id: "bot_east",
        slug: "east",
        name: "巡检助手",
        avatar: "preset:owl/mint",
        enabled: true,
        createdAt: "",
        updatedAt: "",
      },
    ]);

    const view = render(
      <QueryClientProvider client={queryClient}>
        <PromptInput
          value={`请 ${token} 巡检`}
          onChange={() => {}}
          ariaLabel="Bot prompt"
          placeholder="Ask"
        />
      </QueryClientProvider>,
    );

    const avatar = await waitFor(() => {
      const el = view.container.querySelector<HTMLElement>('[data-mention-pill][data-mention-kind="bot"] [data-mention-avatar]');
      expect(el).not.toBeNull();
      return el!;
    });
    expect(avatar.getAttribute("data-bot-avatar-preset")).toBe("owl/mint");
    expect(avatar.getAttribute("data-bot-avatar-bg")).toBe("mint");
    expect(avatar.querySelector("svg")).not.toBeNull();
  });

  it("M6: subscribes UserBubble @Bot mentions to useBots so avatar updates reactively from empty cache", async () => {
    let resolveBots!: (value: unknown) => void;
    const botsPromise = new Promise((resolve) => {
      resolveBots = resolve;
    });
    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/bots") return (await botsPromise) as never;
      return { data: { code: "ok", data: { items: [] } }, response: new Response(null, { status: 200 }) } as never;
    }) as never);

    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const root = createRootRoute();
    const indexRoute = createRoute({
      getParentRoute: () => root,
      path: "/",
      component: () => (
        <UserBubble
          message={{
            content: "请 @[巡检助手](morning://bots/bot_east) 核查状态",
          }}
        />
      ),
    });
    const botRoute = createRoute({
      getParentRoute: () => root,
      path: "/bots/$botID",
      component: () => <div />,
    });
    const router = createRouter({
      routeTree: root.addChildren([indexRoute, botRoute]),
      history: createMemoryHistory({ initialEntries: ["/"] }),
    });

    const view = render(
      <QueryClientProvider client={queryClient}>
        <RouterProvider router={router} />
      </QueryClientProvider>,
    );

    const avatarBefore = await waitFor(() => {
      const el = view.container.querySelector<HTMLElement>('[data-mention-bot="bot_east"] [data-bot-avatar]');
      expect(el).not.toBeNull();
      return el!;
    });
    expect(avatarBefore.getAttribute("data-bot-avatar-preset")).toBe("mushroom/sand");

    await act(async () => {
      resolveBots({
        data: {
          code: "ok",
          data: {
            items: [
              {
                id: "bot_east",
                slug: "east",
                name: "巡检助手",
                avatar: "preset:owl/mint",
                enabled: true,
                createdAt: "",
                updatedAt: "",
              },
            ],
          },
        },
        response: new Response(null, { status: 200 }),
      });
      await Promise.resolve();
    });

    await waitFor(() => {
      const updated = view.container.querySelector<HTMLElement>('[data-mention-bot="bot_east"] [data-bot-avatar]');
      expect(updated?.getAttribute("data-bot-avatar-preset")).toBe("owl/mint");
    });

    queryClient.setQueryData(botKeys.list(), [
      {
        id: "bot_east",
        slug: "east",
        name: "巡检助手",
        avatar: "preset:fox/sky",
        enabled: true,
        createdAt: "",
        updatedAt: "",
      },
    ]);
    await waitFor(() => {
      const updated = view.container.querySelector<HTMLElement>('[data-mention-bot="bot_east"] [data-bot-avatar]');
      expect(updated?.getAttribute("data-bot-avatar-preset")).toBe("fox/sky");
    });
  });
});
