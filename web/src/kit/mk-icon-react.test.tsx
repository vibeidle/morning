// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, describe, expect, it } from "vitest";
import "./index";

declare module "react" {
  namespace JSX {
    interface IntrinsicElements {
      "mk-icon": DetailedHTMLProps<HTMLAttributes<MkIconElement>, MkIconElement> & {
        name?: string;
        size?: number | string;
        "stroke-width"?: number | string;
        strokeWidth?: number | string;
        label?: string;
        icon?: MorningPluginIcon;
      };
    }
  }
}

let root: Root | null = null;
let host: HTMLDivElement | null = null;

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

afterEach(() => {
  if (root) {
    act(() => {
      root?.unmount();
    });
    root = null;
  }
  host?.remove();
  host = null;
});

function shadowSvg(el: Element | null): SVGSVGElement {
  const svg = el?.shadowRoot?.querySelector('svg[part="svg"]');
  if (!(svg instanceof SVGSVGElement)) {
    throw new Error("missing shadow <svg part='svg'>");
  }
  return svg;
}

describe("<mk-icon> React 19 interop", () => {
  it("coerces both numeric strings and numbers for size and strokeWidth via React 19 createRoot", () => {
    host = document.createElement("div");
    document.body.append(host);
    root = createRoot(host);

    act(() => {
      root?.render(
        <div>
          <mk-icon id="str-icon" name="search" size="24" strokeWidth="3" />
          <mk-icon id="num-icon" name="search" size={24} strokeWidth={3} />
        </div>,
      );
    });

    const strSvg = shadowSvg(host.querySelector("#str-icon"));
    expect(strSvg.getAttribute("width")).toBe("24");
    expect(strSvg.getAttribute("height")).toBe("24");
    expect(strSvg.getAttribute("stroke-width")).toBe("3");

    const numSvg = shadowSvg(host.querySelector("#num-icon"));
    expect(numSvg.getAttribute("width")).toBe("24");
    expect(numSvg.getAttribute("height")).toBe("24");
    expect(numSvg.getAttribute("stroke-width")).toBe("3");
  });
});
