// @vitest-environment jsdom
import { cleanup, render, waitFor } from "@testing-library/react";
import { afterEach, describe, expect, it } from "vitest";
import {
  CHANNEL_ICON_KEYS,
  ChannelIcon,
  resolveChannelIconKey,
  type ChannelIconKey,
} from "@/components/channel-icon";
import { VendorMark, type VendorIconKey } from "@/components/model-vendor-icon";
import { PluginIcon } from "@/components/plugins/plugin-icon";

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

describe("ChannelIcon custom protocol icon priority and sanitization", () => {
  it("renders a valid Lucide icon name with higher priority than built-in brand marks", () => {
    const { container } = render(
      <ChannelIcon type="discord" icon={{ name: "sparkles" }} size={16} tone="mono" />,
    );
    const svg = container.querySelector('svg[data-channel-custom-icon="sparkles"]');
    expect(svg).not.toBeNull();
    expect(container.querySelector('svg[data-channel-icon="discord"]')).toBeNull();
    expect(container.querySelector("svg[data-channel-fallback='default']")).toBeNull();
  });

  it("supports string shorthand, lazy Lucide catalog icons, and unknown Lucide name fallback", async () => {
    const shorthand = render(<ChannelIcon type="custom-platform" icon="sparkles" size={16} />);
    expect(shorthand.container.querySelector('svg[data-channel-custom-icon="sparkles"]')).not.toBeNull();
    shorthand.unmount();

    const lazy = render(<ChannelIcon type="custom-platform" icon={{ name: "trending-up" }} size={16} />);
    await waitFor(() => {
      expect(lazy.container.querySelector('svg[data-channel-custom-icon="trending-up"]')).not.toBeNull();
    });
    lazy.unmount();

    const unknown = render(<ChannelIcon type="discord" icon={{ name: "totally-unknown-lucide-xyz" }} size={16} />);
    expect(unknown.container.querySelector('svg[data-channel-icon="discord"]')).not.toBeNull();
    unknown.unmount();
  });

  it("ignores Object.prototype keys like constructor without crashing React", () => {
    for (const protoName of ["constructor", "tostring", "valueof"]) {
      const builtIn = render(<ChannelIcon type="discord" icon={{ name: protoName }} size={16} />);
      expect(builtIn.container.querySelector('svg[data-channel-icon="discord"]')).not.toBeNull();
      expect(builtIn.container.querySelector("[data-channel-custom-icon]")).toBeNull();
      builtIn.unmount();

      const custom = render(<ChannelIcon type="custom-radio" icon={{ name: protoName }} size={16} />);
      expect(custom.container.querySelector("svg[data-channel-fallback='default']")).not.toBeNull();
      expect(custom.container.querySelector("[data-channel-custom-icon]")).toBeNull();
      custom.unmount();

      const plugin = render(<PluginIcon icon={protoName} />);
      expect(plugin.container.querySelector("svg")).not.toBeNull();
      plugin.unmount();
    }
  });

  it("renders a valid single-path SVG icon in stroke (default) and fill modes using currentColor", () => {
    const strokeView = render(
      <ChannelIcon
        type="custom-platform"
        icon={{ path: "M4 12h16M12 4v16" }}
        size={18}
        tone="tinted"
      />,
    );
    const strokeSvg = strokeView.container.querySelector('svg[data-channel-custom-icon="svg"]');
    expect(strokeSvg).not.toBeNull();
    expect(strokeSvg?.getAttribute("viewBox")).toBe("0 0 24 24");
    expect(strokeSvg?.getAttribute("fill")).toBe("none");
    expect(strokeSvg?.getAttribute("stroke")).toBe("currentColor");
    expect(extractPathDs(strokeView.container)).toEqual(["M4 12h16M12 4v16"]);
    strokeView.unmount();

    const fillView = render(
      <ChannelIcon
        type="custom-platform"
        icon={{ path: "M2 2h20v20H2z", viewBox: "0 0 32 32", mode: "fill" }}
        size={20}
        tone="mono"
      />,
    );
    const fillSvg = fillView.container.querySelector('svg[data-channel-custom-icon="svg"]');
    expect(fillSvg).not.toBeNull();
    expect(fillSvg?.getAttribute("viewBox")).toBe("0 0 32 32");
    expect(fillSvg?.getAttribute("fill")).toBe("currentColor");
    expect(fillSvg?.getAttribute("stroke")).toBe("none");
    expect(extractPathDs(fillView.container)).toEqual(["M2 2h20v20H2z"]);
  });

  it("rejects unsafe/XSS or malformed icon specs and falls back to built-in mark or Cable", () => {
    const unsafeSpecs = [
      { path: 'M0 0"><script>alert(1)</script>' },
      { path: "M0 0; javascript:alert(1)" },
      { path: "   " },
      { path: "M" + "0".repeat(2049) },
      { path: "M0 0L10 10", viewBox: "0 0 24" },
      { path: "M0 0L10 10", mode: "both" as unknown as "fill" },
      { name: "Bad_Icon!" },
      { name: "sparkles", path: "M0 0L10 10" },
    ];
    for (const bad of unsafeSpecs) {
      const known = render(<ChannelIcon type="discord" icon={bad} size={16} />);
      expect(known.container.querySelector('svg[data-channel-icon="discord"]')).not.toBeNull();
      expect(known.container.querySelector("[data-channel-custom-icon]")).toBeNull();
      expect(known.container.innerHTML).not.toContain("<script");
      known.unmount();

      const unknown = render(<ChannelIcon type="unknown-custom-channel" icon={bad} size={16} />);
      expect(unknown.container.querySelector("svg[data-channel-fallback='default']")).not.toBeNull();
      expect(unknown.container.querySelector("[data-channel-custom-icon]")).toBeNull();
      unknown.unmount();
    }
  });
});
