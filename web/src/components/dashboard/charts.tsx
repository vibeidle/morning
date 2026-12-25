import { useId, useState } from "react";
import { shellText } from "@/locales/workspace";

export interface ChartDatum {
  key: string;
  label: string;
  value: number;
  formattedValue?: string;
}

interface SafeScale {
  min: number;
  max: number;
  toRatio: (value: number) => number;
  valueAtRatio: (ratio: number) => number;
}

function truncateLabel(text: string, max = 12): string {
  if (text.length <= max) return text;
  return text.slice(0, max - 1) + "…";
}

function formatAxisNumber(n: number): string {
  if (!Number.isFinite(n)) return "0";
  const abs = Math.abs(n);
  if (abs === 0) return "0";
  if (abs >= 1e12 || (abs > 0 && abs < 1e-3)) return n.toExponential(1);
  if (abs >= 1_000_000) return `${(n / 1_000_000).toFixed(1)}M`;
  if (abs >= 1_000) return `${(n / 1_000).toFixed(1)}k`;
  if (Number.isInteger(n)) return String(n);
  return n.toFixed(1);
}

/**
 * createSafeScale normalizes finite numeric domains via half-scaling so extreme mixed-sign spans
 * (e.g. [-1e308, 1e308]) never overflow `max - min` to Infinity or produce NaN SVG coordinates.
 */
function createSafeScale(rawMin: number, rawMax: number): SafeScale {
  let min = Number.isFinite(rawMin) ? rawMin : 0;
  let max = Number.isFinite(rawMax) ? rawMax : 1;
  if (min > max) {
    const tmp = min;
    min = max;
    max = tmp;
  }
  if (min === max) {
    if (min < 0) {
      max = 0;
    } else if (min > 0) {
      min = 0;
    } else {
      max = 1;
    }
  }
  const halfMin = min / 2;
  const halfMax = max / 2;
  const halfSpan = halfMax - halfMin;
  const safeHalfSpan = Number.isFinite(halfSpan) && halfSpan > 0 ? halfSpan : 1;

  return {
    min,
    max,
    toRatio: (value: number) => {
      const v = Number.isFinite(value) ? value : 0;
      const ratio = (v / 2 - halfMin) / safeHalfSpan;
      return Number.isFinite(ratio) ? Math.max(0, Math.min(1, ratio)) : 0;
    },
    valueAtRatio: (ratio: number) => {
      const val = (halfMin + safeHalfSpan * ratio) * 2;
      if (Number.isFinite(val)) return Object.is(val, -0) ? 0 : val;
      return ratio >= 0.5 ? max : min;
    },
  };
}

export function BarChartSVG({
  data,
  title,
  height = 200,
}: {
  data: ChartDatum[];
  title: string;
  height?: number;
}) {
  const [hovered, setHovered] = useState<number | null>(null);
  if (data.length === 0) {
    return (
      <div className="flex h-full min-h-[140px] items-center justify-center text-xs text-muted-foreground">
        {shellText("DashboardNoChartData")}
      </div>
    );
  }

  const width = 460;
  const svgH = Math.max(160, height);
  const padTop = 20;
  const padRight = 14;
  const padBottom = 34;
  const padLeft = 52;
  const plotW = width - padLeft - padRight;
  const plotH = svgH - padTop - padBottom;

  const finiteValues = data.map((d) => (Number.isFinite(d.value) ? d.value : 0));
  const rawMin = Math.min(0, ...finiteValues);
  const rawMax = Math.max(0, ...finiteValues);
  const scale = createSafeScale(rawMin, rawMax === 0 && rawMin === 0 ? 1 : rawMax);

  const ticks = [0, 0.25, 0.5, 0.75, 1].map((ratio) => ({
    ratio,
    value: scale.valueAtRatio(ratio),
    y: padTop + plotH * (1 - ratio),
  }));
  const zeroY = padTop + plotH * (1 - scale.toRatio(0));
  const slotW = plotW / data.length;
  const barW = Math.max(8, Math.min(44, slotW * 0.62));

  const activeDatum = hovered !== null ? data[hovered] : undefined;

  return (
    <div className="relative h-full w-full select-none" data-chart-kind="bar">
      {activeDatum && (
        <div
          role="status"
          className="pointer-events-none absolute top-1 right-1 z-10 rounded-control border border-border bg-popover px-2 py-1 text-xs text-popover-foreground shadow-xs"
        >
          <span className="font-medium">{activeDatum.label}</span>
          <span className="mx-1.5 text-muted-foreground">·</span>
          <span className="font-mono tabular-nums">{activeDatum.formattedValue ?? activeDatum.value}</span>
        </div>
      )}
      <svg
        role="img"
        aria-label={title || shellText("DashboardWidgetBar")}
        viewBox={`0 0 ${width} ${svgH}`}
        className="h-full w-full overflow-visible"
        preserveAspectRatio="xMidYMid meet"
      >
        {ticks.map((tick) => (
          <g key={tick.ratio}>
            <line
              x1={padLeft}
              x2={width - padRight}
              y1={tick.y}
              y2={tick.y}
              stroke="var(--border)"
              strokeDasharray="2 3"
              strokeWidth={1}
            />
            <text
              x={padLeft - 6}
              y={tick.y + 3}
              textAnchor="end"
              fontSize="10"
              fill="var(--muted-foreground)"
            >
              {formatAxisNumber(tick.value)}
            </text>
          </g>
        ))}

        <line
          data-zero-baseline="true"
          x1={padLeft}
          x2={width - padRight}
          y1={zeroY}
          y2={zeroY}
          stroke="var(--border)"
          strokeWidth={1.25}
        />

        {data.map((item, idx) => {
          const val = Number.isFinite(item.value) ? item.value : 0;
          const valY = padTop + plotH * (1 - scale.toRatio(val));
          const isNegative = val < 0;
          const rawBarH = isNegative ? valY - zeroY : zeroY - valY;
          const barH = val === 0 ? 1 : Math.max(2, rawBarH);
          const x = padLeft + idx * slotW + (slotW - barW) / 2;
          const y = isNegative ? zeroY : Math.min(valY, zeroY - barH);
          const labelY = isNegative
            ? Math.min(padTop + plotH + 11, y + barH + 11)
            : Math.max(12, y - 5);
          const isHot = hovered === idx;
          return (
            <g
              key={item.key}
              onMouseEnter={() => setHovered(idx)}
              onMouseLeave={() => setHovered((cur) => (cur === idx ? null : cur))}
              onFocus={() => setHovered(idx)}
              onBlur={() => setHovered((cur) => (cur === idx ? null : cur))}
              tabIndex={0}
              className="cursor-pointer outline-none"
            >
              <rect
                data-bar-sign={isNegative ? "negative" : "positive"}
                x={x}
                y={y}
                width={barW}
                height={barH}
                rx={3}
                fill={isNegative ? "var(--destructive)" : "var(--primary)"}
                fillOpacity={isHot ? 1 : 0.82}
              />
              {data.length <= 10 && (
                <text
                  x={x + barW / 2}
                  y={labelY}
                  textAnchor="middle"
                  fontSize="10"
                  fill="var(--foreground)"
                  fillOpacity={isHot ? 1 : 0.78}
                >
                  {formatAxisNumber(val)}
                </text>
              )}
              <text
                x={x + barW / 2}
                y={svgH - 10}
                textAnchor="middle"
                fontSize="10"
                fill="var(--muted-foreground)"
              >
                {truncateLabel(item.label, data.length > 8 ? 6 : 10)}
              </text>
              <title>{`${item.label}: ${item.formattedValue ?? item.value}`}</title>
            </g>
          );
        })}
      </svg>
    </div>
  );
}

export function LineChartSVG({
  data,
  title,
  height = 200,
}: {
  data: ChartDatum[];
  title: string;
  height?: number;
}) {
  const gradID = useId();
  const [hovered, setHovered] = useState<number | null>(null);
  if (data.length === 0) {
    return (
      <div className="flex h-full min-h-[140px] items-center justify-center text-xs text-muted-foreground">
        {shellText("DashboardNoChartData")}
      </div>
    );
  }

  const width = 460;
  const svgH = Math.max(160, height);
  const padTop = 20;
  const padRight = 18;
  const padBottom = 34;
  const padLeft = 52;
  const plotW = width - padLeft - padRight;
  const plotH = svgH - padTop - padBottom;

  const finiteValues = data.map((d) => (Number.isFinite(d.value) ? d.value : 0));
  const rawMin = Math.min(0, ...finiteValues);
  const rawMax = Math.max(0, ...finiteValues);
  const scale = createSafeScale(rawMin, rawMax === 0 && rawMin === 0 ? 1 : rawMax);

  const ticks = [0, 0.25, 0.5, 0.75, 1].map((ratio) => ({
    ratio,
    value: scale.valueAtRatio(ratio),
    y: padTop + plotH * (1 - ratio),
  }));
  const zeroY = padTop + plotH * (1 - scale.toRatio(0));

  const points = data.map((item, idx) => {
    const x = data.length === 1 ? padLeft + plotW / 2 : padLeft + (idx / (data.length - 1)) * plotW;
    const y = padTop + plotH * (1 - scale.toRatio(item.value));
    return { ...item, x, y };
  });

  const linePoints = points.map((p) => `${p.x.toFixed(1)},${p.y.toFixed(1)}`).join(" ");
  const areaPath =
    points.length >= 2
      ? `M ${points[0].x.toFixed(1)} ${zeroY.toFixed(1)} ` +
        points.map((p) => `L ${p.x.toFixed(1)} ${p.y.toFixed(1)}`).join(" ") +
        ` L ${points[points.length - 1].x.toFixed(1)} ${zeroY.toFixed(1)} Z`
      : "";

  const labelStep = Math.max(1, Math.ceil(points.length / 6));
  const activeDatum = hovered !== null ? points[hovered] : undefined;

  return (
    <div className="relative h-full w-full select-none" data-chart-kind="line">
      {activeDatum && (
        <div
          role="status"
          className="pointer-events-none absolute top-1 right-1 z-10 rounded-control border border-border bg-popover px-2 py-1 text-xs text-popover-foreground shadow-xs"
        >
          <span className="font-medium">{activeDatum.label}</span>
          <span className="mx-1.5 text-muted-foreground">·</span>
          <span className="font-mono tabular-nums">{activeDatum.formattedValue ?? activeDatum.value}</span>
        </div>
      )}
      <svg
        role="img"
        aria-label={title || shellText("DashboardWidgetLine")}
        viewBox={`0 0 ${width} ${svgH}`}
        className="h-full w-full overflow-visible"
        preserveAspectRatio="xMidYMid meet"
      >
        <defs>
          <linearGradient id={gradID} x1="0" y1="0" x2="0" y2="1">
            <stop offset="0%" stopColor="var(--primary)" stopOpacity={0.22} />
            <stop offset="100%" stopColor="var(--primary)" stopOpacity={0.01} />
          </linearGradient>
        </defs>
        {ticks.map((tick) => (
          <g key={tick.ratio}>
            <line
              x1={padLeft}
              x2={width - padRight}
              y1={tick.y}
              y2={tick.y}
              stroke="var(--border)"
              strokeDasharray={tick.ratio === 0 ? undefined : "2 3"}
              strokeWidth={1}
            />
            <text
              x={padLeft - 6}
              y={tick.y + 3}
              textAnchor="end"
              fontSize="10"
              fill="var(--muted-foreground)"
            >
              {formatAxisNumber(tick.value)}
            </text>
          </g>
        ))}

        {areaPath && <path d={areaPath} fill={`url(#${gradID})`} />}
        {points.length >= 2 && (
          <polyline
            fill="none"
            stroke="var(--primary)"
            strokeWidth={2}
            strokeLinejoin="round"
            strokeLinecap="round"
            points={linePoints}
          />
        )}

        {points.map((pt, idx) => {
          const isHot = hovered === idx;
          const showLabel = idx === 0 || idx === points.length - 1 || idx % labelStep === 0;
          return (
            <g
              key={pt.key}
              onMouseEnter={() => setHovered(idx)}
              onMouseLeave={() => setHovered((cur) => (cur === idx ? null : cur))}
              onFocus={() => setHovered(idx)}
              onBlur={() => setHovered((cur) => (cur === idx ? null : cur))}
              tabIndex={0}
              className="cursor-pointer outline-none"
            >
              <circle
                cx={pt.x}
                cy={pt.y}
                r={isHot ? 5 : 3.2}
                fill="var(--card)"
                stroke="var(--primary)"
                strokeWidth={2}
              />
              {showLabel && (
                <text
                  x={pt.x}
                  y={svgH - 10}
                  textAnchor="middle"
                  fontSize="10"
                  fill="var(--muted-foreground)"
                >
                  {truncateLabel(pt.label, 10)}
                </text>
              )}
              <title>{`${pt.label}: ${pt.formattedValue ?? pt.value}`}</title>
            </g>
          );
        })}
      </svg>
    </div>
  );
}
