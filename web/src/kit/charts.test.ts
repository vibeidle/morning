// @vitest-environment jsdom
import { describe, expect, it } from "vitest";
import { renderChart } from "./charts";

describe("morningKit.chart", () => {
  it("renders bar, horizontalBar, line, area, pie, and donut SVG charts and supports update/destroy", () => {
    const container = document.createElement("div");
    const sample = [
      { label: "Alpha", value: 12 },
      { label: "Beta", value: 28 },
      { label: "<script>alert(1)</script>", value: 16 },
    ];

    const types: MorningKitChartType[] = ["bar", "horizontalBar", "line", "area", "pie", "donut"];
    const handle = renderChart(container, { type: "bar", title: "Weekly Deals", data: sample });

    for (const type of types) {
      handle.update({ type, title: `Chart ${type}`, data: sample, height: 200, width: 400 });
      const svg = container.querySelector("svg.mk-chart-svg");
      expect(svg).not.toBeNull();
      expect(container.querySelector("script")).toBeNull();
      expect(container.textContent).toContain(`Chart ${type}`);
    }

    handle.update({ type: "bar", data: [], emptyText: "Nothing yet" });
    expect(container.querySelector(".mk-empty")?.textContent).toBe("Nothing yet");

    handle.destroy();
    expect(container.childNodes.length).toBe(0);
  });
});
