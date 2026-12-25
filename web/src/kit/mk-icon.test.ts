// @vitest-environment jsdom
import { afterEach, describe, expect, it } from "vitest";
import { PLUGIN_LUCIDE_ICONS } from "@/components/plugins/plugin-icon";
import { ALLOWED_HEADER_ICONS } from "@/lib/view-bridge/types";
import "./index";
import { resolveKitIcon } from "./icons/icons";

afterEach(() => {
  document.body.replaceChildren();
});

function createIcon(): MkIconElement {
  const el = document.createElement("mk-icon");
  document.body.append(el);
  return el;
}

function shadowSvg(el: MkIconElement): SVGSVGElement {
  const svg = el.shadowRoot?.querySelector("svg[part='svg']");
  if (!(svg instanceof SVGSVGElement)) {
    throw new Error("missing shadow <svg part='svg'>");
  }
  return svg;
}

describe("<mk-icon>", () => {
  it("covers all 32 host PLUGIN_LUCIDE_ICONS and all 12 ALLOWED_HEADER_ICONS", () => {
    for (const name of Object.keys(PLUGIN_LUCIDE_ICONS)) {
      expect(resolveKitIcon(name), `missing plugin icon ${name}`).toBeDefined();
    }
    for (const name of ALLOWED_HEADER_ICONS) {
      expect(resolveKitIcon(name), `missing header icon ${name}`).toBeDefined();
    }
  });

  it("renders allowlisted icons with configurable size, stroke-width, and accessibility", () => {
    const el = createIcon();
    el.setAttribute("name", "search");
    const svg = shadowSvg(el);
    expect(svg.getAttribute("width")).toBe("16");
    expect(svg.getAttribute("height")).toBe("16");
    expect(svg.getAttribute("stroke-width")).toBe("1.75");
    expect(svg.getAttribute("aria-hidden")).toBe("true");
    expect(svg.getAttribute("role")).toBeNull();
    expect(svg.children.length).toBe(resolveKitIcon("search")?.length);

    el.size = 20;
    el.strokeWidth = 2;
    el.label = "Search chats";
    expect(el.getAttribute("size")).toBe("20");
    expect(el.getAttribute("stroke-width")).toBe("2");
    expect(svg.getAttribute("width")).toBe("20");
    expect(svg.getAttribute("stroke-width")).toBe("2");
    expect(svg.getAttribute("aria-hidden")).toBeNull();
    expect(svg.getAttribute("role")).toBe("img");
    expect(svg.getAttribute("aria-label")).toBe("Search chats");

    (el as unknown as { size: string | number; strokeWidth: string | number }).size = "24";
    (el as unknown as { size: string | number; strokeWidth: string | number }).strokeWidth = "3";
    expect(el.size).toBe(24);
    expect(el.strokeWidth).toBe(3);
    expect(svg.getAttribute("width")).toBe("24");
    expect(svg.getAttribute("height")).toBe("24");
    expect(svg.getAttribute("stroke-width")).toBe("3");

    (el as unknown as { size: string | number; strokeWidth: string | number }).size = "invalid";
    (el as unknown as { size: string | number; strokeWidth: string | number }).strokeWidth = "-1";
    expect(el.size).toBe(16);
    expect(el.strokeWidth).toBe(1.75);
  });

  it("renders sanitized custom single-path SVG icons in stroke and fill modes", () => {
    const el = createIcon();
    el.icon = { path: "M2 12L12 2L22 12Z", viewBox: "0 0 24 24", mode: "fill" };
    const svg = shadowSvg(el);
    expect(svg.getAttribute("fill")).toBe("currentColor");
    expect(svg.getAttribute("stroke")).toBe("none");
    expect(svg.getAttribute("viewBox")).toBe("0 0 24 24");
    expect(svg.children).toHaveLength(1);
    expect(svg.children[0].tagName.toLowerCase()).toBe("path");
    expect(svg.children[0].getAttribute("d")).toBe("M2 12L12 2L22 12Z");

    el.icon = { path: "M4 12h16", viewBox: "invalid-viewbox", mode: "stroke" };
    expect(svg.getAttribute("viewBox")).toBe("0 0 24 24");
    expect(svg.getAttribute("fill")).toBe("none");
    expect(svg.getAttribute("stroke")).toBe("currentColor");
  });

  it("silently falls back to puzzle for unknown names or unsafe custom SVG specs", () => {
    const puzzleD = resolveKitIcon("puzzle")?.[0];
    const invalidSpecs: MorningPluginIcon[] = [
      "nonexistent-icon-name",
      { name: "unknown-icon" },
      { path: 'M0 0" onload="alert(1)' },
      { path: "<script>alert(1)</script>" },
      { path: "M" + "0 ".repeat(2050) },
      { path: "   " },
      { path: "M0 0L10 10", mode: "script" as unknown as "stroke" },
    ];

    for (const spec of invalidSpecs) {
      const el = createIcon();
      el.icon = spec;
      const svg = shadowSvg(el);
      expect(svg.children).toHaveLength(1);
      expect(svg.children[0].getAttribute("d")).toBe(puzzleD);
      expect(svg.querySelector("script")).toBeNull();
    }
  });
});
