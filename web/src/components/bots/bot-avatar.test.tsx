// @vitest-environment jsdom
import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { BotAvatar } from "@/components/bots/bot-avatar";
import { BotAvatarPicker } from "@/components/bots/bot-avatar-picker";
import { PluginBotAvatar } from "@/components/plugins/plugin-ui-meta";
import {
  BOT_AVATAR_COLORS,
  BOT_AVATAR_MASCOTS,
  defaultBotAvatarPreset,
  formatBotAvatarPreset,
  parseBotAvatarPreset,
  resolveBotAvatar,
} from "@/lib/bot-avatar";
import { chooseLocale } from "@/locales/locale-state";

describe("BotAvatar & BotAvatarPicker", () => {
  beforeEach(() => chooseLocale("en"));
  afterEach(() => {
    cleanup();
    chooseLocale("");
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
    expect(beforeRename.kind).toBe("preset");
    if (beforeRename.kind === "preset") {
      expect(beforeRename.preset).toEqual(defaultBotAvatarPreset("bot_01abc"));
    }
  });

  it("renders cartoon SVG presets across all 4 size tiers, disabled grayscale state, and external URL fallback", () => {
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
    expect(xs.getAttribute("data-bot-avatar-preset")).toBe("fox/sky");
    expect(xs.getAttribute("data-bot-avatar-bg")).toBe("sky");
    expect(xs.getAttribute("data-bot-avatar-detail")).toBe("hide");
    expect(xs.querySelector("svg")).not.toBeNull();
    expect(xs.querySelector("feGaussianBlur")).toBeNull();

    const sm = view.container.querySelector<HTMLElement>('[data-bot-avatar="Cat"]')!;
    expect(sm.className).toContain("size-5");
    expect(sm.className).toContain("rounded-[5px]");
    expect(sm.getAttribute("data-bot-avatar-detail")).toBe("hide");

    const md = view.container.querySelector<HTMLElement>('[data-bot-avatar="Bear"]')!;
    expect(md.className).toContain("size-7");
    expect(md.className).toContain("rounded-[7px]");
    expect(md.getAttribute("data-bot-avatar-detail")).toBe("show");

    const lg = view.container.querySelector<HTMLElement>('[data-bot-avatar="Owl"]')!;
    expect(lg.className).toContain("size-[52px]");
    expect(lg.className).toContain("rounded-[14px]");
    expect(lg.className).toContain("grayscale");
    expect(lg.className).toContain("opacity-50");

    const ext = view.container.querySelector<HTMLElement>('[data-bot-avatar="Ext"]')!;
    const img = ext.querySelector("img");
    expect(img).not.toBeNull();
    expect(img?.getAttribute("src")).toBe("https://example.test/avatar.png");
    fireEvent.error(img!);
    expect(ext.querySelector("img")).toBeNull();
    expect(ext.querySelector("svg")).not.toBeNull();

    const plugin = view.container.querySelector<HTMLElement>('[data-bot-avatar="Plugin Bot"]')!;
    expect(plugin.getAttribute("data-bot-avatar-preset")).toBe("robot/sand");
    expect(plugin.querySelector("svg")).not.toBeNull();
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
});
