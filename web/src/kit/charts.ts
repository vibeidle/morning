const SVG_NS = "http://www.w3.org/2000/svg";

const DEFAULT_PALETTE = [
  "var(--morning-primary, light-dark(#1c1c21, #ededf1))",
  "var(--morning-success, light-dark(#189a58, #6fd99b))",
  "var(--morning-warning, light-dark(#b45309, #f2b544))",
  "var(--morning-destructive, light-dark(#d13b3b, #f28b82))",
  "var(--morning-ring, light-dark(#707079, #a1a1aa))",
  "var(--morning-muted-foreground, light-dark(#63636b, #9c9ca6))",
];

function svgEl<K extends keyof SVGElementTagNameMap>(
  tag: K,
  attrs: Record<string, string | number> = {},
): SVGElementTagNameMap[K] {
  const el = document.createElementNS(SVG_NS, tag);
  for (const [k, v] of Object.entries(attrs)) {
    el.setAttribute(k, String(v));
  }
  return el;
}

function defaultFormatValue(value: number): string {
  if (!Number.isFinite(value)) return "0";
  if (Math.abs(value) >= 1_000_000) return `${(value / 1_000_000).toFixed(1)}M`;
  if (Math.abs(value) >= 10_000) return `${(value / 1_000).toFixed(1)}k`;
  return Number.isInteger(value) ? String(value) : value.toFixed(1);
}

function colorFor(datum: MorningKitChartDatum, index: number): string {
  return datum.color && datum.color.trim() ? datum.color.trim() : DEFAULT_PALETTE[index % DEFAULT_PALETTE.length]!;
}

function buildLegend(
  data: readonly MorningKitChartDatum[],
  formatValue: (v: number) => string,
): HTMLDivElement {
  const legend = document.createElement("div");
  legend.className = "mk-chart-legend";
  data.forEach((d, i) => {
    const item = document.createElement("span");
    item.className = "mk-chart-legend-item";
    const swatch = document.createElement("span");
    swatch.className = "mk-chart-swatch";
    swatch.style.background = colorFor(d, i);
    const label = document.createElement("span");
    label.textContent = `${d.label}: ${formatValue(d.value)}`;
    item.append(swatch, label);
    legend.appendChild(item);
  });
  return legend;
}

function renderVerticalBars(
  svg: SVGSVGElement,
  data: readonly MorningKitChartDatum[],
  width: number,
  height: number,
  showValues: boolean,
  formatValue: (v: number) => string,
): void {
  const padTop = showValues ? 22 : 12;
  const padBottom = 28;
  const padX = 14;
  const plotW = Math.max(40, width - padX * 2);
  const plotH = Math.max(40, height - padTop - padBottom);
  const maxVal = Math.max(1, ...data.map((d) => Math.max(0, d.value)));
  const step = plotW / Math.max(1, data.length);
  const barW = Math.max(8, Math.min(48, step * 0.62));

  svg.appendChild(
    svgEl("line", {
      x1: padX,
      y1: padTop + plotH,
      x2: padX + plotW,
      y2: padTop + plotH,
      stroke: "var(--morning-border, light-dark(#e5e5ea, #2e2e34))",
      "stroke-width": 1,
    }),
  );

  data.forEach((d, i) => {
    const val = Math.max(0, d.value);
    const h = (val / maxVal) * plotH;
    const x = padX + i * step + (step - barW) / 2;
    const y = padTop + plotH - h;
    const rect = svgEl("rect", {
      x: x.toFixed(1),
      y: y.toFixed(1),
      width: barW.toFixed(1),
      height: Math.max(1, h).toFixed(1),
      rx: 3,
      fill: colorFor(d, i),
    });
    const tip = svgEl("title");
    tip.textContent = `${d.label}: ${formatValue(d.value)}`;
    rect.appendChild(tip);
    svg.appendChild(rect);

    if (showValues) {
      const valText = svgEl("text", {
        x: (x + barW / 2).toFixed(1),
        y: Math.max(11, y - 5).toFixed(1),
        "text-anchor": "middle",
        "font-size": 11,
        fill: "var(--morning-muted-foreground, light-dark(#63636b, #9c9ca6))",
      });
      valText.textContent = formatValue(d.value);
      svg.appendChild(valText);
    }

    const lbl = svgEl("text", {
      x: (x + barW / 2).toFixed(1),
      y: (padTop + plotH + 16).toFixed(1),
      "text-anchor": "middle",
      "font-size": 11,
      fill: "var(--morning-muted-foreground, light-dark(#63636b, #9c9ca6))",
    });
    lbl.textContent = d.label.length > 14 ? `${d.label.slice(0, 13)}…` : d.label;
    svg.appendChild(lbl);
  });
}

function renderHorizontalBars(
  svg: SVGSVGElement,
  data: readonly MorningKitChartDatum[],
  width: number,
  height: number,
  showValues: boolean,
  formatValue: (v: number) => string,
): void {
  const labelW = Math.min(120, Math.max(64, width * 0.28));
  const valueW = showValues ? 52 : 12;
  const plotW = Math.max(40, width - labelW - valueW - 12);
  const rowH = Math.max(20, (height - 12) / Math.max(1, data.length));
  const barH = Math.max(8, Math.min(22, rowH * 0.58));
  const maxVal = Math.max(1, ...data.map((d) => Math.max(0, d.value)));

  data.forEach((d, i) => {
    const val = Math.max(0, d.value);
    const w = (val / maxVal) * plotW;
    const cy = 6 + i * rowH + rowH / 2;

    const lbl = svgEl("text", {
      x: (labelW - 8).toFixed(1),
      y: (cy + 4).toFixed(1),
      "text-anchor": "end",
      "font-size": 12,
      fill: "var(--morning-foreground, light-dark(#1c1c21, #ededf1))",
    });
    lbl.textContent = d.label.length > 16 ? `${d.label.slice(0, 15)}…` : d.label;
    svg.appendChild(lbl);

    const rect = svgEl("rect", {
      x: labelW.toFixed(1),
      y: (cy - barH / 2).toFixed(1),
      width: Math.max(2, w).toFixed(1),
      height: barH.toFixed(1),
      rx: 3,
      fill: colorFor(d, i),
    });
    const tip = svgEl("title");
    tip.textContent = `${d.label}: ${formatValue(d.value)}`;
    rect.appendChild(tip);
    svg.appendChild(rect);

    if (showValues) {
      const valText = svgEl("text", {
        x: (labelW + w + 6).toFixed(1),
        y: (cy + 4).toFixed(1),
        "font-size": 11,
        fill: "var(--morning-muted-foreground, light-dark(#63636b, #9c9ca6))",
      });
      valText.textContent = formatValue(d.value);
      svg.appendChild(valText);
    }
  });
}

function renderLineOrArea(
  svg: SVGSVGElement,
  data: readonly MorningKitChartDatum[],
  width: number,
  height: number,
  isArea: boolean,
  showValues: boolean,
  formatValue: (v: number) => string,
): void {
  const padTop = showValues ? 22 : 14;
  const padBottom = 28;
  const padX = 20;
  const plotW = Math.max(40, width - padX * 2);
  const plotH = Math.max(40, height - padTop - padBottom);
  const values = data.map((d) => d.value);
  const minVal = Math.min(0, ...values);
  const maxVal = Math.max(minVal + 1, ...values);
  const span = maxVal - minVal;
  const strokeColor = colorFor(data[0] ?? { label: "", value: 0 }, 0);

  const points = data.map((d, i) => {
    const x = data.length === 1 ? padX + plotW / 2 : padX + (i / (data.length - 1)) * plotW;
    const y = padTop + plotH - ((d.value - minVal) / span) * plotH;
    return { x, y, d };
  });

  svg.appendChild(
    svgEl("line", {
      x1: padX,
      y1: padTop + plotH,
      x2: padX + plotW,
      y2: padTop + plotH,
      stroke: "var(--morning-border, light-dark(#e5e5ea, #2e2e34))",
      "stroke-width": 1,
    }),
  );

  if (isArea && points.length > 0) {
    const first = points[0]!;
    const last = points[points.length - 1]!;
    const areaPath =
      `M ${first.x.toFixed(1)} ${(padTop + plotH).toFixed(1)} ` +
      points.map((p) => `L ${p.x.toFixed(1)} ${p.y.toFixed(1)}`).join(" ") +
      ` L ${last.x.toFixed(1)} ${(padTop + plotH).toFixed(1)} Z`;
    svg.appendChild(
      svgEl("path", {
        d: areaPath,
        fill: strokeColor,
        "fill-opacity": 0.14,
      }),
    );
  }

  if (points.length > 1) {
    const linePath = points.map((p, i) => `${i === 0 ? "M" : "L"} ${p.x.toFixed(1)} ${p.y.toFixed(1)}`).join(" ");
    svg.appendChild(
      svgEl("path", {
        d: linePath,
        fill: "none",
        stroke: strokeColor,
        "stroke-width": 2,
        "stroke-linecap": "round",
        "stroke-linejoin": "round",
      }),
    );
  }

  const labelStep = Math.max(1, Math.ceil(points.length / 8));
  points.forEach((p, i) => {
    const dot = svgEl("circle", {
      cx: p.x.toFixed(1),
      cy: p.y.toFixed(1),
      r: 3.5,
      fill: p.d.color || strokeColor,
    });
    const tip = svgEl("title");
    tip.textContent = `${p.d.label}: ${formatValue(p.d.value)}`;
    dot.appendChild(tip);
    svg.appendChild(dot);

    if (showValues && (i % labelStep === 0 || i === points.length - 1)) {
      const valText = svgEl("text", {
        x: p.x.toFixed(1),
        y: Math.max(11, p.y - 7).toFixed(1),
        "text-anchor": "middle",
        "font-size": 11,
        fill: "var(--morning-muted-foreground, light-dark(#63636b, #9c9ca6))",
      });
      valText.textContent = formatValue(p.d.value);
      svg.appendChild(valText);
    }

    if (i % labelStep === 0 || i === points.length - 1) {
      const lbl = svgEl("text", {
        x: p.x.toFixed(1),
        y: (padTop + plotH + 16).toFixed(1),
        "text-anchor": "middle",
        "font-size": 11,
        fill: "var(--morning-muted-foreground, light-dark(#63636b, #9c9ca6))",
      });
      lbl.textContent = p.d.label.length > 12 ? `${p.d.label.slice(0, 11)}…` : p.d.label;
      svg.appendChild(lbl);
    }
  });
}

function renderPieOrDonut(
  svg: SVGSVGElement,
  data: readonly MorningKitChartDatum[],
  width: number,
  height: number,
  isDonut: boolean,
  formatValue: (v: number) => string,
): void {
  const cx = width / 2;
  const cy = height / 2;
  const radius = Math.max(24, Math.min(width, height) / 2 - 12);
  const innerRadius = isDonut ? radius * 0.56 : 0;
  const total = data.reduce((sum, d) => sum + Math.max(0, d.value), 0);
  if (total <= 0) return;

  let angle = -Math.PI / 2;
  data.forEach((d, i) => {
    const val = Math.max(0, d.value);
    if (val <= 0) return;
    const sweep = (val / total) * Math.PI * 2;
    const endAngle = angle + sweep;
    const largeArc = sweep > Math.PI ? 1 : 0;
    const x1 = cx + radius * Math.cos(angle);
    const y1 = cy + radius * Math.sin(angle);
    const x2 = cx + radius * Math.cos(endAngle);
    const y2 = cy + radius * Math.sin(endAngle);

    let pathD: string;
    if (sweep >= Math.PI * 2 - 1e-4) {
      const circle = svgEl("circle", {
        cx: cx.toFixed(1),
        cy: cy.toFixed(1),
        r: radius.toFixed(1),
        fill: colorFor(d, i),
      });
      const tip = svgEl("title");
      tip.textContent = `${d.label}: ${formatValue(d.value)} (100%)`;
      circle.appendChild(tip);
      svg.appendChild(circle);
      if (isDonut) {
        svg.appendChild(
          svgEl("circle", {
            cx: cx.toFixed(1),
            cy: cy.toFixed(1),
            r: innerRadius.toFixed(1),
            fill: "var(--morning-card, light-dark(#fff, #202024))",
          }),
        );
      }
      angle = endAngle;
      return;
    }

    if (isDonut) {
      const ix1 = cx + innerRadius * Math.cos(endAngle);
      const iy1 = cy + innerRadius * Math.sin(endAngle);
      const ix2 = cx + innerRadius * Math.cos(angle);
      const iy2 = cy + innerRadius * Math.sin(angle);
      pathD = `M ${x1.toFixed(2)} ${y1.toFixed(2)} A ${radius.toFixed(2)} ${radius.toFixed(2)} 0 ${largeArc} 1 ${x2.toFixed(2)} ${y2.toFixed(2)} L ${ix1.toFixed(2)} ${iy1.toFixed(2)} A ${innerRadius.toFixed(2)} ${innerRadius.toFixed(2)} 0 ${largeArc} 0 ${ix2.toFixed(2)} ${iy2.toFixed(2)} Z`;
    } else {
      pathD = `M ${cx.toFixed(2)} ${cy.toFixed(2)} L ${x1.toFixed(2)} ${y1.toFixed(2)} A ${radius.toFixed(2)} ${radius.toFixed(2)} 0 ${largeArc} 1 ${x2.toFixed(2)} ${y2.toFixed(2)} Z`;
    }

    const slice = svgEl("path", { d: pathD, fill: colorFor(d, i) });
    const pct = ((val / total) * 100).toFixed(1);
    const tip = svgEl("title");
    tip.textContent = `${d.label}: ${formatValue(d.value)} (${pct}%)`;
    slice.appendChild(tip);
    svg.appendChild(slice);
    angle = endAngle;
  });

  if (isDonut) {
    const center = svgEl("text", {
      x: cx.toFixed(1),
      y: (cy + 5).toFixed(1),
      "text-anchor": "middle",
      "font-size": 15,
      "font-weight": 600,
      fill: "var(--morning-foreground, light-dark(#1c1c21, #ededf1))",
    });
    center.textContent = formatValue(total);
    svg.appendChild(center);
  }
}

/**
 * Renders a lightweight, theme-aware, zero-dependency SVG chart into container and returns an update/destroy handle.
 */
export function renderChart(container: HTMLElement, initialOptions: MorningKitChartOptions): MorningKitChartHandle {
  const draw = (options: MorningKitChartOptions) => {
    container.replaceChildren();
    const wrapper = document.createElement("div");
    wrapper.className = "mk-chart";
    const data = Array.isArray(options.data) ? options.data : [];
    const height = Math.max(100, Math.round(options.height ?? 220));
    const width = Math.max(240, Math.round(options.width ?? (container.clientWidth || 480)));
    const formatValue = options.formatValue ?? defaultFormatValue;
    const showValues = options.showValues ?? true;
    const showLegend = options.showLegend ?? (options.type === "pie" || options.type === "donut");

    if (options.title) {
      const heading = document.createElement("div");
      heading.className = "mk-chart-title";
      heading.textContent = options.title;
      wrapper.appendChild(heading);
    }

    if (data.length === 0) {
      const empty = document.createElement("div");
      empty.className = "mk-empty";
      empty.textContent = options.emptyText ?? "No data";
      wrapper.appendChild(empty);
      container.appendChild(wrapper);
      return;
    }

    const svg = svgEl("svg", {
      viewBox: `0 0 ${width} ${height}`,
      role: "img",
      "aria-label": options.title || `${options.type} chart`,
      class: "mk-chart-svg",
    });
    svg.style.width = "100%";
    svg.style.height = `${height}px`;
    svg.style.display = "block";

    switch (options.type) {
      case "horizontalBar":
        renderHorizontalBars(svg, data, width, height, showValues, formatValue);
        break;
      case "line":
        renderLineOrArea(svg, data, width, height, false, showValues, formatValue);
        break;
      case "area":
        renderLineOrArea(svg, data, width, height, true, showValues, formatValue);
        break;
      case "pie":
        renderPieOrDonut(svg, data, width, height, false, formatValue);
        break;
      case "donut":
        renderPieOrDonut(svg, data, width, height, true, formatValue);
        break;
      case "bar":
      default:
        renderVerticalBars(svg, data, width, height, showValues, formatValue);
        break;
    }

    wrapper.appendChild(svg);
    if (showLegend) {
      wrapper.appendChild(buildLegend(data, formatValue));
    }
    container.appendChild(wrapper);
  };

  draw(initialOptions);

  return {
    update(nextOptions: MorningKitChartOptions) {
      draw(nextOptions);
    },
    destroy() {
      container.replaceChildren();
    },
  };
}
