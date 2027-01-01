import type { BotAvatarMascot } from "./bot-avatar";

const SVG_NS = "http://www.w3.org/2000/svg";

export type BotAvatarShape =
  | {
      tag: "path";
      d: string;
      fill?: string;
      stroke?: string;
      strokeWidth?: string;
      strokeLinecap?: "round" | "butt" | "square";
      strokeLinejoin?: "round" | "miter" | "bevel";
      transform?: string;
      detail?: boolean;
      opacity?: string;
    }
  | {
      tag: "ellipse";
      cx: string;
      cy: string;
      rx: string;
      ry: string;
      fill: string;
      detail?: boolean;
      opacity?: string;
    }
  | {
      tag: "circle";
      cx: string;
      cy: string;
      r: string;
      fill: string;
      detail?: boolean;
      opacity?: string;
    }
  | {
      tag: "rect";
      x: string;
      y: string;
      width: string;
      height: string;
      rx: string;
      fill: string;
      detail?: boolean;
    }
  | {
      tag: "g";
      transform: string;
      children: readonly BotAvatarShape[];
    };

/** Declarative vector primitives for all 16 flat geometric cartoon BotAvatar mascots (32x32 viewBox). */
export const BOT_AVATAR_SHAPES: Record<BotAvatarMascot, readonly BotAvatarShape[]> = {
  fox: [
    { tag: "path", d: "M3.6 19 L3.4 3.2 Q3.5 1.4 5 2.5 L15.5 11 Z", fill: "#e9773d" },
    { tag: "path", d: "M6 12.5 L5.9 6.2 L10.3 9.8 Z", fill: "#8a3f22" },
    {
      tag: "g",
      transform: "matrix(-1 0 0 1 32 0)",
      children: [
        { tag: "path", d: "M3.6 19 L3.4 3.2 Q3.5 1.4 5 2.5 L15.5 11 Z", fill: "#e9773d" },
        { tag: "path", d: "M6 12.5 L5.9 6.2 L10.3 9.8 Z", fill: "#8a3f22" },
      ],
    },
    { tag: "path", d: "M3 16.5 Q7.5 8.6 16 8.6 Q24.5 8.6 29 16.5 Q27 25 16 31 Q5 25 3 16.5 Z", fill: "#e9773d" },
    { tag: "path", d: "M3 16.5 Q11 17 16 25 Q21 17 29 16.5 Q27 25 16 31 Q5 25 3 16.5 Z", fill: "#fff6ec" },
    { tag: "ellipse", cx: "10.4", cy: "17", rx: "2.1", ry: "2.5", fill: "#2b2a33" },
    { tag: "circle", cx: "11.1", cy: "16.1", r: "0.75", fill: "#fff", detail: true },
    { tag: "ellipse", cx: "21.6", cy: "17", rx: "2.1", ry: "2.5", fill: "#2b2a33" },
    { tag: "circle", cx: "22.3", cy: "16.1", r: "0.75", fill: "#fff", detail: true },
    { tag: "ellipse", cx: "16", cy: "28", rx: "2.4", ry: "1.8", fill: "#2b2a33" },
  ],
  cat: [
    { tag: "path", d: "M4 17 L4.6 4.4 Q4.8 2.7 6.3 3.6 L15 9.5 Z", fill: "#f0a94a" },
    { tag: "path", d: "M6.9 11.5 L7.2 7 L10.7 9.4 Z", fill: "#f8cfc0" },
    {
      tag: "g",
      transform: "matrix(-1 0 0 1 32 0)",
      children: [
        { tag: "path", d: "M4 17 L4.6 4.4 Q4.8 2.7 6.3 3.6 L15 9.5 Z", fill: "#f0a94a" },
        { tag: "path", d: "M6.9 11.5 L7.2 7 L10.7 9.4 Z", fill: "#f8cfc0" },
      ],
    },
    { tag: "ellipse", cx: "16", cy: "20", rx: "13", ry: "10.8", fill: "#f0a94a" },
    { tag: "path", d: "M16 10.4 v3.2 M11.9 11.2 l.5 2.5 M20.1 11.2 l-.5 2.5", fill: "none", stroke: "#b96d1b", strokeWidth: "1.9", strokeLinecap: "round", strokeLinejoin: "round" },
    { tag: "ellipse", cx: "10.4", cy: "19.3", rx: "2.1", ry: "2.5", fill: "#2b2a33" },
    { tag: "circle", cx: "11.1", cy: "18.4", r: "0.75", fill: "#fff", detail: true },
    { tag: "ellipse", cx: "21.6", cy: "19.3", rx: "2.1", ry: "2.5", fill: "#2b2a33" },
    { tag: "circle", cx: "22.3", cy: "18.4", r: "0.75", fill: "#fff", detail: true },
    { tag: "ellipse", cx: "6.8", cy: "22.8", rx: "2", ry: "1.3", fill: "#ef7f6c", opacity: "0.75", detail: true },
    { tag: "ellipse", cx: "25.2", cy: "22.8", rx: "2", ry: "1.3", fill: "#ef7f6c", opacity: "0.75", detail: true },
    { tag: "path", d: "M12.8 23.4 q1.6 1.9 3.2 0 q1.6 1.9 3.2 0", fill: "none", stroke: "#2b2a33", strokeWidth: "1.6", strokeLinecap: "round", strokeLinejoin: "round" },
  ],
  bear: [
    { tag: "ellipse", cx: "6.8", cy: "9.2", rx: "4.9", ry: "4.9", fill: "#b07c53" },
    { tag: "ellipse", cx: "6.8", cy: "9.2", rx: "2.3", ry: "2.3", fill: "#dcb391" },
    {
      tag: "g",
      transform: "matrix(-1 0 0 1 32 0)",
      children: [
        { tag: "ellipse", cx: "6.8", cy: "9.2", rx: "4.9", ry: "4.9", fill: "#b07c53" },
        { tag: "ellipse", cx: "6.8", cy: "9.2", rx: "2.3", ry: "2.3", fill: "#dcb391" },
      ],
    },
    { tag: "ellipse", cx: "16", cy: "19.6", rx: "12.6", ry: "11.4", fill: "#b07c53" },
    { tag: "ellipse", cx: "16", cy: "23.4", rx: "5.6", ry: "4.4", fill: "#f0d9c0" },
    { tag: "ellipse", cx: "10.5", cy: "17.3", rx: "2.1", ry: "2.5", fill: "#2b2a33" },
    { tag: "circle", cx: "11.2", cy: "16.4", r: "0.75", fill: "#fff", detail: true },
    { tag: "ellipse", cx: "21.5", cy: "17.3", rx: "2.1", ry: "2.5", fill: "#2b2a33" },
    { tag: "circle", cx: "22.2", cy: "16.4", r: "0.75", fill: "#fff", detail: true },
    { tag: "ellipse", cx: "16", cy: "21.6", rx: "2.3", ry: "1.6", fill: "#2b2a33" },
    { tag: "path", d: "M14.4 25 q1.6 1.3 3.2 0", fill: "none", stroke: "#2b2a33", strokeWidth: "1.4", strokeLinecap: "round", strokeLinejoin: "round" },
  ],
  rabbit: [
    {
      tag: "g",
      transform: "rotate(-7 11 9)",
      children: [
        { tag: "ellipse", cx: "10.8", cy: "8.6", rx: "3.7", ry: "8.6", fill: "#fffdf8" },
        { tag: "ellipse", cx: "10.8", cy: "9", rx: "1.6", ry: "5.6", fill: "#f5a9ad" },
      ],
    },
    {
      tag: "g",
      transform: "matrix(-1 0 0 1 32 0)",
      children: [
        {
          tag: "g",
          transform: "rotate(-7 11 9)",
          children: [
            { tag: "ellipse", cx: "10.8", cy: "8.6", rx: "3.7", ry: "8.6", fill: "#fffdf8" },
            { tag: "ellipse", cx: "10.8", cy: "9", rx: "1.6", ry: "5.6", fill: "#f5a9ad" },
          ],
        },
      ],
    },
    { tag: "ellipse", cx: "16", cy: "21.8", rx: "11.6", ry: "9.8", fill: "#fffdf8" },
    { tag: "ellipse", cx: "11.1", cy: "20.6", rx: "2.1", ry: "2.5", fill: "#2b2a33" },
    { tag: "circle", cx: "11.8", cy: "19.7", r: "0.75", fill: "#fff", detail: true },
    { tag: "ellipse", cx: "20.9", cy: "20.6", rx: "2.1", ry: "2.5", fill: "#2b2a33" },
    { tag: "circle", cx: "21.6", cy: "19.7", r: "0.75", fill: "#fff", detail: true },
    { tag: "ellipse", cx: "8", cy: "24", rx: "2", ry: "1.3", fill: "#f2918f", opacity: "0.75", detail: true },
    { tag: "ellipse", cx: "24", cy: "24", rx: "2", ry: "1.3", fill: "#f2918f", opacity: "0.75", detail: true },
    { tag: "ellipse", cx: "16", cy: "23.3", rx: "1.5", ry: "1.1", fill: "#ec7f88" },
    { tag: "path", d: "M14.3 25.4 q1.7 1.5 3.4 0", fill: "none", stroke: "#2b2a33", strokeWidth: "1.4", strokeLinecap: "round", strokeLinejoin: "round" },
  ],
  dog: [
    { tag: "ellipse", cx: "16", cy: "18.8", rx: "11.2", ry: "12", fill: "#fff4e4" },
    { tag: "ellipse", cx: "21.4", cy: "16.8", rx: "4.3", ry: "5", fill: "#8f5f41" },
    { tag: "path", d: "M9.5 7.6 Q1.4 6.8 1.5 17.5 Q1.7 26 5.6 26 Q9.4 25.6 9.3 17.5 Q9.3 11.5 9.5 7.6 Z", fill: "#8f5f41" },
    {
      tag: "g",
      transform: "matrix(-1 0 0 1 32 0)",
      children: [
        { tag: "path", d: "M9.5 7.6 Q1.4 6.8 1.5 17.5 Q1.7 26 5.6 26 Q9.4 25.6 9.3 17.5 Q9.3 11.5 9.5 7.6 Z", fill: "#8f5f41" },
      ],
    },
    { tag: "ellipse", cx: "10.9", cy: "17.2", rx: "2.1", ry: "2.5", fill: "#2b2a33" },
    { tag: "ellipse", cx: "21.1", cy: "17.2", rx: "2.1", ry: "2.5", fill: "#2b2a33" },
    { tag: "circle", cx: "11.6", cy: "16.3", r: "0.75", fill: "#fff", detail: true },
    { tag: "circle", cx: "21.8", cy: "16.3", r: "0.8", fill: "#fff" },
    { tag: "ellipse", cx: "16", cy: "21.3", rx: "2.6", ry: "1.9", fill: "#2b2a33" },
    { tag: "path", d: "M14.2 24.4 h3.6 v2 a1.8 1.8 0 0 1 -3.6 0 Z", fill: "#ef7f88" },
  ],
  koala: [
    { tag: "ellipse", cx: "5.9", cy: "12", rx: "5.9", ry: "5.9", fill: "#8291a5" },
    { tag: "ellipse", cx: "5.9", cy: "12.2", rx: "3", ry: "3", fill: "#f3c9cd" },
    {
      tag: "g",
      transform: "matrix(-1 0 0 1 32 0)",
      children: [
        { tag: "ellipse", cx: "5.9", cy: "12", rx: "5.9", ry: "5.9", fill: "#8291a5" },
        { tag: "ellipse", cx: "5.9", cy: "12.2", rx: "3", ry: "3", fill: "#f3c9cd" },
      ],
    },
    { tag: "ellipse", cx: "16", cy: "19", rx: "11", ry: "11.4", fill: "#8291a5" },
    { tag: "ellipse", cx: "10.1", cy: "17.4", rx: "2.1", ry: "2.5", fill: "#2b2a33" },
    { tag: "circle", cx: "10.8", cy: "16.5", r: "0.75", fill: "#fff", detail: true },
    { tag: "ellipse", cx: "21.9", cy: "17.4", rx: "2.1", ry: "2.5", fill: "#2b2a33" },
    { tag: "circle", cx: "22.6", cy: "16.5", r: "0.75", fill: "#fff", detail: true },
    { tag: "ellipse", cx: "16", cy: "20.6", rx: "2.7", ry: "3.7", fill: "#353541" },
    { tag: "path", d: "M14 26.6 q2 1.4 4 0", fill: "none", stroke: "#353541", strokeWidth: "1.4", strokeLinecap: "round", strokeLinejoin: "round" },
  ],
  penguin: [
    { tag: "path", d: "M3.6 34 V16.4 A12.4 12.6 0 0 1 28.4 16.4 V34 Z", fill: "#5a86c6" },
    { tag: "path", d: "M16 13 Q12.6 9 8.9 12 Q5.6 15.8 7.4 21.6 Q9.6 29 16 29 Q22.4 29 24.6 21.6 Q26.4 15.8 23.1 12 Q19.4 9 16 13 Z", fill: "#fdfefe" },
    { tag: "ellipse", cx: "11.2", cy: "17.6", rx: "2.1", ry: "2.5", fill: "#2b2a33" },
    { tag: "circle", cx: "11.9", cy: "16.7", r: "0.75", fill: "#fff", detail: true },
    { tag: "ellipse", cx: "20.8", cy: "17.6", rx: "2.1", ry: "2.5", fill: "#2b2a33" },
    { tag: "circle", cx: "21.5", cy: "16.7", r: "0.75", fill: "#fff", detail: true },
    { tag: "ellipse", cx: "9", cy: "21.6", rx: "2", ry: "1.3", fill: "#f2918f", opacity: "0.75", detail: true },
    { tag: "ellipse", cx: "23", cy: "21.6", rx: "2", ry: "1.3", fill: "#f2918f", opacity: "0.75", detail: true },
    { tag: "path", d: "M12.7 20.4 H19.3 Q20.2 20.4 19.6 21.2 L16.9 24.6 Q16 25.6 15.1 24.6 L12.4 21.2 Q11.8 20.4 12.7 20.4 Z", fill: "#f59a35" },
  ],
  duck: [
    { tag: "path", d: "M15.6 8.5 Q15.8 4.6 12.9 3.4 M16.4 8.5 Q16.8 4.2 20 3.6", fill: "none", stroke: "#f7c52e", strokeWidth: "3.2", strokeLinecap: "round", strokeLinejoin: "round" },
    { tag: "ellipse", cx: "16", cy: "19", rx: "12.2", ry: "11.8", fill: "#f7c52e" },
    { tag: "ellipse", cx: "10", cy: "16.6", rx: "2.1", ry: "2.5", fill: "#2b2a33" },
    { tag: "circle", cx: "10.7", cy: "15.7", r: "0.75", fill: "#fff", detail: true },
    { tag: "ellipse", cx: "22", cy: "16.6", rx: "2.1", ry: "2.5", fill: "#2b2a33" },
    { tag: "circle", cx: "22.7", cy: "15.7", r: "0.75", fill: "#fff", detail: true },
    { tag: "ellipse", cx: "7", cy: "20.6", rx: "2", ry: "1.3", fill: "#f08a4e", opacity: "0.75", detail: true },
    { tag: "ellipse", cx: "25", cy: "20.6", rx: "2", ry: "1.3", fill: "#f08a4e", opacity: "0.75", detail: true },
    { tag: "ellipse", cx: "16", cy: "22.4", rx: "7", ry: "3.7", fill: "#ef7d2d" },
    { tag: "path", d: "M10.9 22.3 Q16 24.4 21.1 22.3", fill: "none", stroke: "#a84a12", strokeWidth: "1.3", strokeLinecap: "round", strokeLinejoin: "round" },
  ],
  owl: [
    { tag: "path", d: "M4 3.6 Q9.6 7.8 16 7.8 Q22.4 7.8 28 3.6 Q29.6 11 29.2 19.5 Q28.4 31 16 31 Q3.6 31 2.8 19.5 Q2.4 11 4 3.6 Z", fill: "#8c70bd" },
    { tag: "ellipse", cx: "10", cy: "16.6", rx: "5.9", ry: "5.9", fill: "#fffaf0" },
    { tag: "ellipse", cx: "10.6", cy: "16.8", rx: "2.9", ry: "2.9", fill: "#2b2a33" },
    { tag: "circle", cx: "11.6", cy: "15.7", r: "1", fill: "#fff", detail: true },
    {
      tag: "g",
      transform: "matrix(-1 0 0 1 32 0)",
      children: [
        { tag: "ellipse", cx: "10", cy: "16.6", rx: "5.9", ry: "5.9", fill: "#fffaf0" },
        { tag: "ellipse", cx: "10.6", cy: "16.8", rx: "2.9", ry: "2.9", fill: "#2b2a33" },
        { tag: "circle", cx: "11.6", cy: "15.7", r: "1", fill: "#fff", detail: true },
      ],
    },
    { tag: "path", d: "M16 18.6 L18.7 21.6 L16 26 L13.3 21.6 Z", fill: "#f59a35" },
  ],
  frog: [
    { tag: "ellipse", cx: "8.3", cy: "8.8", rx: "5.7", ry: "5.7", fill: "#62b369" },
    {
      tag: "g",
      transform: "matrix(-1 0 0 1 32 0)",
      children: [
        { tag: "ellipse", cx: "8.3", cy: "8.8", rx: "5.7", ry: "5.7", fill: "#62b369" },
      ],
    },
    { tag: "ellipse", cx: "16", cy: "20", rx: "13.6", ry: "10.8", fill: "#62b369" },
    { tag: "ellipse", cx: "8.3", cy: "8.7", rx: "3.7", ry: "3.7", fill: "#fff" },
    { tag: "ellipse", cx: "8.8", cy: "8.9", rx: "2.1", ry: "2.1", fill: "#2b2a33" },
    {
      tag: "g",
      transform: "matrix(-1 0 0 1 32 0)",
      children: [
        { tag: "ellipse", cx: "8.3", cy: "8.7", rx: "3.7", ry: "3.7", fill: "#fff" },
        { tag: "ellipse", cx: "8.8", cy: "8.9", rx: "2.1", ry: "2.1", fill: "#2b2a33" },
      ],
    },
    { tag: "path", d: "M8.6 20.6 Q16 27.4 23.4 20.6", fill: "none", stroke: "#1f5a31", strokeWidth: "1.9", strokeLinecap: "round", strokeLinejoin: "round" },
  ],
  octopus: [
    { tag: "path", d: "M7.6 21 Q7.4 27.6 3.6 28 M13 23 V29.4 M19 23 V29.4 M24.4 21 Q24.6 27.6 28.4 28", fill: "none", stroke: "#e8798f", strokeWidth: "5", strokeLinecap: "round", strokeLinejoin: "round" },
    { tag: "ellipse", cx: "16", cy: "14", rx: "11.8", ry: "11.6", fill: "#e8798f" },
    { tag: "ellipse", cx: "11.2", cy: "15.4", rx: "2.1", ry: "2.5", fill: "#2b2a33" },
    { tag: "circle", cx: "11.9", cy: "14.5", r: "0.75", fill: "#fff", detail: true },
    { tag: "ellipse", cx: "20.8", cy: "15.4", rx: "2.1", ry: "2.5", fill: "#2b2a33" },
    { tag: "circle", cx: "21.5", cy: "14.5", r: "0.75", fill: "#fff", detail: true },
    { tag: "ellipse", cx: "7.8", cy: "18.8", rx: "2", ry: "1.3", fill: "#b93e5c", opacity: "0.75", detail: true },
    { tag: "ellipse", cx: "24.2", cy: "18.8", rx: "2", ry: "1.3", fill: "#b93e5c", opacity: "0.75", detail: true },
    { tag: "ellipse", cx: "16", cy: "19.8", rx: "1.6", ry: "1.8", fill: "#7d2440" },
  ],
  ghost: [
    { tag: "path", d: "M4.8 14.6 A11.2 11.8 0 0 1 27.2 14.6 V28.6 Q27.2 30.8 25.2 29.5 L22.4 27.6 L19.9 29.7 Q19.2 30.3 18.5 29.7 L16 27.6 L13.5 29.7 Q12.8 30.3 12.1 29.7 L9.6 27.6 L6.8 29.5 Q4.8 30.8 4.8 28.6 Z", fill: "#f6f2ff" },
    { tag: "ellipse", cx: "11.9", cy: "14.8", rx: "2.1", ry: "3.2", fill: "#2b2a33" },
    { tag: "circle", cx: "12.6", cy: "13.9", r: "0.75", fill: "#fff", detail: true },
    { tag: "ellipse", cx: "20.1", cy: "14.8", rx: "2.1", ry: "3.2", fill: "#2b2a33" },
    { tag: "circle", cx: "20.8", cy: "13.9", r: "0.75", fill: "#fff", detail: true },
    { tag: "ellipse", cx: "8.7", cy: "19", rx: "2", ry: "1.3", fill: "#c9a4ee", opacity: "0.75", detail: true },
    { tag: "ellipse", cx: "23.3", cy: "19", rx: "2", ry: "1.3", fill: "#c9a4ee", opacity: "0.75", detail: true },
    { tag: "ellipse", cx: "16", cy: "20.8", rx: "1.7", ry: "2.1", fill: "#2b2a33" },
  ],
  cloud: [
    { tag: "path", d: "M8.2 27.6 A6.6 6.6 0 0 1 6.9 14.6 A9.4 9.4 0 0 1 24.4 12 A7.9 7.9 0 0 1 23.8 27.6 Z", fill: "#fcfeff" },
    { tag: "ellipse", cx: "11.6", cy: "18.4", rx: "2.1", ry: "2.5", fill: "#2b2a33" },
    { tag: "circle", cx: "12.3", cy: "17.5", r: "0.75", fill: "#fff", detail: true },
    { tag: "ellipse", cx: "20.4", cy: "18.4", rx: "2.1", ry: "2.5", fill: "#2b2a33" },
    { tag: "circle", cx: "21.1", cy: "17.5", r: "0.75", fill: "#fff", detail: true },
    { tag: "ellipse", cx: "8", cy: "21.8", rx: "2", ry: "1.3", fill: "#8fbdf0", opacity: "0.75", detail: true },
    { tag: "ellipse", cx: "24", cy: "21.8", rx: "2", ry: "1.3", fill: "#8fbdf0", opacity: "0.75", detail: true },
    { tag: "path", d: "M13.8 22.2 q2.2 2.2 4.4 0", fill: "none", stroke: "#2b2a33", strokeWidth: "1.6", strokeLinecap: "round", strokeLinejoin: "round" },
  ],
  sun: [
    { tag: "path", d: "M16 5.2 V2.9", transform: "rotate(0 16 16)", stroke: "#ee8a26", strokeWidth: "4.6", strokeLinecap: "round" },
    { tag: "path", d: "M16 5.2 V2.9", transform: "rotate(45 16 16)", stroke: "#ee8a26", strokeWidth: "4.6", strokeLinecap: "round" },
    { tag: "path", d: "M16 5.2 V2.9", transform: "rotate(90 16 16)", stroke: "#ee8a26", strokeWidth: "4.6", strokeLinecap: "round" },
    { tag: "path", d: "M16 5.2 V2.9", transform: "rotate(135 16 16)", stroke: "#ee8a26", strokeWidth: "4.6", strokeLinecap: "round" },
    { tag: "path", d: "M16 5.2 V2.9", transform: "rotate(180 16 16)", stroke: "#ee8a26", strokeWidth: "4.6", strokeLinecap: "round" },
    { tag: "path", d: "M16 5.2 V2.9", transform: "rotate(225 16 16)", stroke: "#ee8a26", strokeWidth: "4.6", strokeLinecap: "round" },
    { tag: "path", d: "M16 5.2 V2.9", transform: "rotate(270 16 16)", stroke: "#ee8a26", strokeWidth: "4.6", strokeLinecap: "round" },
    { tag: "path", d: "M16 5.2 V2.9", transform: "rotate(315 16 16)", stroke: "#ee8a26", strokeWidth: "4.6", strokeLinecap: "round" },
    { tag: "ellipse", cx: "16", cy: "16", rx: "10.2", ry: "10.2", fill: "#fdc43f" },
    { tag: "ellipse", cx: "12.1", cy: "15.2", rx: "2.1", ry: "2.5", fill: "#2b2a33" },
    { tag: "circle", cx: "12.8", cy: "14.3", r: "0.75", fill: "#fff", detail: true },
    { tag: "ellipse", cx: "19.9", cy: "15.2", rx: "2.1", ry: "2.5", fill: "#2b2a33" },
    { tag: "circle", cx: "20.6", cy: "14.3", r: "0.75", fill: "#fff", detail: true },
    { tag: "ellipse", cx: "9.1", cy: "18.6", rx: "2", ry: "1.3", fill: "#f08a4e", opacity: "0.75", detail: true },
    { tag: "ellipse", cx: "22.9", cy: "18.6", rx: "2", ry: "1.3", fill: "#f08a4e", opacity: "0.75", detail: true },
    { tag: "path", d: "M13.4 19 q2.6 2.8 5.2 0", fill: "none", stroke: "#2b2a33", strokeWidth: "1.6", strokeLinecap: "round", strokeLinejoin: "round" },
  ],
  mushroom: [
    { tag: "path", d: "M7 17 H25 V23.4 Q25 31 16 31 Q7 31 7 23.4 Z", fill: "#fff1dc" },
    { tag: "path", d: "M1.8 16.6 Q2.6 2.8 16 2.8 Q29.4 2.8 30.2 16.6 Q30.2 19.4 27.4 19.4 H4.6 Q1.8 19.4 1.8 16.6 Z", fill: "#dc5a50" },
    { tag: "ellipse", cx: "9.2", cy: "11.4", rx: "2.9", ry: "2.9", fill: "#fff6ec" },
    { tag: "ellipse", cx: "19.8", cy: "7.8", rx: "2.4", ry: "2.4", fill: "#fff6ec" },
    { tag: "ellipse", cx: "24.6", cy: "14.2", rx: "2.1", ry: "2.1", fill: "#fff6ec" },
    { tag: "ellipse", cx: "12.1", cy: "23.2", rx: "1.9", ry: "2.2", fill: "#2b2a33" },
    { tag: "circle", cx: "12.8", cy: "22.3", r: "0.75", fill: "#fff", detail: true },
    { tag: "ellipse", cx: "19.9", cy: "23.2", rx: "1.9", ry: "2.2", fill: "#2b2a33" },
    { tag: "circle", cx: "20.6", cy: "22.3", r: "0.75", fill: "#fff", detail: true },
    { tag: "path", d: "M14.6 26.6 q1.4 1.2 2.8 0", fill: "none", stroke: "#2b2a33", strokeWidth: "1.4", strokeLinecap: "round", strokeLinejoin: "round" },
  ],
  robot: [
    { tag: "path", d: "M16 4 V8", fill: "none", stroke: "#44699a", strokeWidth: "2.2", strokeLinecap: "round", strokeLinejoin: "round" },
    { tag: "ellipse", cx: "16", cy: "3.6", rx: "2.5", ry: "2.5", fill: "#f5a63a" },
    { tag: "rect", x: "1.4", y: "14", width: "5", height: "8", rx: "2.2", fill: "#44699a" },
    { tag: "rect", x: "25.6", y: "14", width: "5", height: "8", rx: "2.2", fill: "#44699a" },
    { tag: "rect", x: "4", y: "7.4", width: "24", height: "22", rx: "7", fill: "#6c9ad2" },
    { tag: "rect", x: "7", y: "11.4", width: "18", height: "13", rx: "4.6", fill: "#26303f" },
    { tag: "ellipse", cx: "12", cy: "16.8", rx: "1.9", ry: "2.3", fill: "#8ff0dc" },
    { tag: "ellipse", cx: "20", cy: "16.8", rx: "1.9", ry: "2.3", fill: "#8ff0dc" },
    { tag: "path", d: "M13.8 20.8 q2.2 1.7 4.4 0", fill: "none", stroke: "#8ff0dc", strokeWidth: "1.5", strokeLinecap: "round", strokeLinejoin: "round" },
  ],
};

function appendSvgShape(parent: Element, shape: BotAvatarShape): void {
  const el = document.createElementNS(SVG_NS, shape.tag);
  if (shape.tag === "g") {
    el.setAttribute("transform", shape.transform);
    for (const child of shape.children) {
      appendSvgShape(el, child);
    }
    parent.appendChild(el);
    return;
  }
  if (shape.detail) el.setAttribute("class", "bot-avatar-detail");
  if (shape.tag === "path") {
    el.setAttribute("d", shape.d);
    if (shape.fill !== undefined) el.setAttribute("fill", shape.fill);
    if (shape.stroke !== undefined) el.setAttribute("stroke", shape.stroke);
    if (shape.strokeWidth !== undefined) el.setAttribute("stroke-width", shape.strokeWidth);
    if (shape.strokeLinecap !== undefined) el.setAttribute("stroke-linecap", shape.strokeLinecap);
    if (shape.strokeLinejoin !== undefined) el.setAttribute("stroke-linejoin", shape.strokeLinejoin);
    if (shape.transform !== undefined) el.setAttribute("transform", shape.transform);
    if (shape.opacity !== undefined) el.setAttribute("opacity", shape.opacity);
  } else if (shape.tag === "ellipse") {
    el.setAttribute("cx", shape.cx);
    el.setAttribute("cy", shape.cy);
    el.setAttribute("rx", shape.rx);
    el.setAttribute("ry", shape.ry);
    el.setAttribute("fill", shape.fill);
    if (shape.opacity !== undefined) el.setAttribute("opacity", shape.opacity);
  } else if (shape.tag === "circle") {
    el.setAttribute("cx", shape.cx);
    el.setAttribute("cy", shape.cy);
    el.setAttribute("r", shape.r);
    el.setAttribute("fill", shape.fill);
    if (shape.opacity !== undefined) el.setAttribute("opacity", shape.opacity);
  } else if (shape.tag === "rect") {
    el.setAttribute("x", shape.x);
    el.setAttribute("y", shape.y);
    el.setAttribute("width", shape.width);
    el.setAttribute("height", shape.height);
    el.setAttribute("rx", shape.rx);
    el.setAttribute("fill", shape.fill);
  }
  parent.appendChild(el);
}

/** Builds a DOM SVGElement for the given mascot without innerHTML. */
export function buildMascotSvgElement(mascot: BotAvatarMascot): SVGSVGElement {
  const svg = document.createElementNS(SVG_NS, "svg");
  svg.setAttribute("viewBox", "0 0 32 32");
  svg.setAttribute("aria-hidden", "true");
  svg.setAttribute("class", "block size-full");
  for (const shape of BOT_AVATAR_SHAPES[mascot]) {
    appendSvgShape(svg, shape);
  }
  return svg;
}
