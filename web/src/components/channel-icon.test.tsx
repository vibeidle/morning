// @vitest-environment jsdom
import { cleanup, render } from "@testing-library/react";
import { afterEach, describe, expect, it } from "vitest";
import {
  CHANNEL_ICON_KEYS,
  ChannelIcon,
  resolveChannelIconKey,
  type ChannelIconKey,
} from "@/components/channel-icon";
import { VendorMark, type VendorIconKey } from "@/components/model-vendor-icon";

afterEach(() => {
  cleanup();
});

const COLOR_LITERAL_RE = /#[0-9a-f]{3,8}\b|\b(?:rgba?|hsla?|oklch)\s*\(/i;

function extractPathDs(container: HTMLElement): string[] {
  return Array.from(container.querySelectorAll("svg path")).map((node) => node.getAttribute("d") ?? "");
}

describe("ChannelIcon official SVG registry and single-source parity", () => {
  it("renders all 37 canonical channel icons as 24x24 pure-fill monochrome SVGs", () => {
    expect(CHANNEL_ICON_KEYS.length).toBeGreaterThanOrEqual(37);
    for (const key of CHANNEL_ICON_KEYS) {
      const { container, unmount } = render(<ChannelIcon type={key} size={16} tone="mono" />);
      const svg = container.querySelector("svg");
      expect(svg, `missing svg for ${key}`).not.toBeNull();
      expect(svg?.getAttribute("data-channel-icon")).toBe(key);
      expect(svg?.getAttribute("viewBox")).toBe("0 0 24 24");
      expect(svg?.getAttribute("fill")).toBe("currentColor");
      expect(svg?.getAttribute("fill-rule")).toBe("evenodd");
      expect(svg?.getAttribute("aria-hidden")).toBe("true");
      expect(svg?.getAttribute("focusable")).toBe("false");
      expect(svg?.hasAttribute("stroke"), `unexpected root stroke on ${key}`).toBe(false);
      expect(svg?.hasAttribute("stroke-width"), `unexpected root stroke-width on ${key}`).toBe(false);
      expect(COLOR_LITERAL_RE.test(svg?.outerHTML ?? ""), `hardcoded color inside svg for ${key}`).toBe(false);
      expect(svg?.querySelectorAll("path").length ?? 0, `expected path geometry for ${key}`).toBeGreaterThan(0);
      expect(
        svg?.querySelectorAll("circle, rect, ellipse, line, polygon, polyline").length ?? 0,
        `unexpected non-path primitive in ${key}`,
      ).toBe(0);
      expect(svg?.querySelectorAll("[stroke], [stroke-width]").length ?? 0, `unexpected stroke in ${key}`).toBe(0);
      unmount();
    }
  });

  it("resolves all channel aliases case-insensitively and falls back to Cable for unknown types", () => {
    const aliasCases: readonly [string, ChannelIconKey][] = [
      ["morning-cli", "morning"],
      ["lark", "feishu"],
      ["tg", "telegram"],
      ["claude", "claude-code"],
      ["gemini", "gemini-cli"],
      ["github-copilot", "copilot"],
      ["codeium", "windsurf"],
      ["roo-code", "cline"],
      ["messages", "imessage"],
      ["microsoft-teams", "teams"],
      ["element", "matrix"],
      ["facebook-messenger", "messenger"],
      ["ig", "instagram"],
      ["twitter", "x"],
      ["mail", "email"],
    ];
    for (const [alias, canonical] of aliasCases) {
      expect(resolveChannelIconKey(alias)).toBe(canonical);
      const { container, unmount } = render(<ChannelIcon type={alias} size={16} tone="tinted" />);
      expect(container.querySelector(`svg[data-channel-icon="${canonical}"]`)).not.toBeNull();
      unmount();
    }

    expect(resolveChannelIconKey("unknown-custom-channel")).toBeNull();
    expect(resolveChannelIconKey("")).toBeNull();
    const fallback = render(<ChannelIcon type="unknown-custom-channel" size={16} />);
    expect(fallback.container.querySelector("svg[data-channel-fallback='default']")).not.toBeNull();
    fallback.unmount();
  });

  it("shares identical SVG path geometry between overlapping Coding Agents and Model Vendors", () => {
    const sharedPairs: readonly [ChannelIconKey, VendorIconKey][] = [
      ["codex", "openai"],
      ["claude-code", "anthropic"],
      ["gemini-cli", "google"],
      ["qwen-code", "alibaba"],
    ];
    for (const [channelKey, vendorKey] of sharedPairs) {
      const ch = render(<ChannelIcon type={channelKey} size={16} />);
      const vn = render(<VendorMark vendor={vendorKey} size={16} />);
      expect(extractPathDs(ch.container), `${channelKey} vs ${vendorKey} path drift`).toEqual(extractPathDs(vn.container));
      ch.unmount();
      vn.unmount();
    }
  });

  it("retains the OpenCode brand mark for historical opencode Channels", () => {
    expect(resolveChannelIconKey("opencode")).toBe("opencode");
    const { container } = render(<ChannelIcon type="opencode" size={18} tone="tinted" />);
    const svg = container.querySelector('svg[data-channel-icon="opencode"]');
    expect(svg).not.toBeNull();
    expect(extractPathDs(container).length).toBeGreaterThan(0);
  });
});
