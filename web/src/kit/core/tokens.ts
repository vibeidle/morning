const TOKEN_SPEC =
  "bg|background|#fff|#19191b;" +
  "fg|foreground|#1c1c21|#ededf1;" +
  "mu|muted|#f1f1f4|#27272b;" +
  "mf|muted-foreground|#63636b|#9c9ca6;" +
  "fa|faint|#85858d|#85858f;" +
  "cd|card|#fff|#202024;" +
  "cf|card-foreground|#1c1c21|#ededf1;" +
  "po|popover|#fff|#242428;" +
  "pf|popover-foreground|#1c1c21|#ededf1;" +
  "bd|border|#e5e5ea|#2e2e34;" +
  "bs|border-subtle|#ededf1|#26262b;" +
  "in|input|#d8d8de|#3a3a40;" +
  "rg|ring|#707079|#a1a1aa;" +
  "hv|hover|rgb(28 28 33/.055)|rgb(255 255 255/.06);" +
  "ac|active|rgb(28 28 33/.095)|rgb(255 255 255/.11);" +
  "sl|selected|#ededf1|#2c2c32;" +
  "pr|primary|#1c1c21|#ededf1;" +
  "prf|primary-foreground|#fff|#18181b;" +
  "prs|primary-soft|#ededf1|#2c2c32;" +
  "ds|destructive|#d13b3b|#f28b82;" +
  "dsf|destructive-foreground|#fff|#0d1626;" +
  "dss|destructive-soft|#fbe9e7|#3a1d1b;" +
  "su|success|#189a58|#6fd99b;" +
  "sus|success-soft|#e2f1e7|#16301f;" +
  "wa|warning|#b45309|#f2b544;" +
  "was|warning-soft|#fbf0dc|#33280f;" +
  "sc|scrim|rgb(15 15 15/.32)|rgb(0 0 0/.5);" +
  "mk|mark|#1c1c21|#ededf1;" +
  "sp|shadow-popover|0 0 0 .5px rgb(20 22 30/.1),0 2px 8px rgb(20 22 30/.06),0 16px 40px rgb(20 22 30/.14);" +
  "sd|shadow-dialog|0 0 0 .5px rgb(20 22 30/.1),0 24px 64px -12px rgb(15 15 15/.28);" +
  "rc|radius-control|6px;" +
  "rk|radius-card|8px;" +
  "rd|radius-dialog|12px";

const TOKEN_ROWS = TOKEN_SPEC.split(";").map((row) => row.split("|"));

/** Canonical Shadow DOM fallback stylesheet defining private --_* aliases over the 33 frozen --morning-* tokens. */
export const TOKEN_FALLBACK_CSS: string =
  `:host{${TOKEN_ROWS.map(([s, n, l]) => `--_${s}:var(--morning-${n},${l})`).join(";")}}:host([hidden]),[hidden]{display:none}` +
  `@supports (color:light-dark(#fff,#000)){:host{${TOKEN_ROWS.filter((r) => r[3]).map(([s, n, l, d]) => `--_${s}:var(--morning-${n},light-dark(${l},${d}))`).join(";")}}}`;

/** KitStyleSheet represents either a constructable CSSStyleSheet or raw CSS text when adoptedStyleSheets is unavailable. */
export type KitStyleSheet = CSSStyleSheet | string;

let supportsConstructableSheets: boolean | undefined;

function canUseAdoptedStyleSheets(): boolean {
  if (supportsConstructableSheets !== undefined) return supportsConstructableSheets;
  try {
    if (typeof CSSStyleSheet !== "function" || typeof CSSStyleSheet.prototype.replaceSync !== "function") {
      return (supportsConstructableSheets = false);
    }
    new CSSStyleSheet().replaceSync("");
    return (supportsConstructableSheets = true);
  } catch {
    return (supportsConstructableSheets = false);
  }
}

/** Creates a shared constructable stylesheet when supported, or returns raw CSS text for <style> fallback. */
export function createStyleSheet(css: string): KitStyleSheet {
  if (!canUseAdoptedStyleSheets()) return css;
  const sheet = new CSSStyleSheet();
  sheet.replaceSync(css);
  return sheet;
}

/** Returns a memoized lazy getter for a shared Shadow DOM stylesheet. */
export function lazySheet(css: string): () => KitStyleSheet {
  let cached: KitStyleSheet | undefined;
  return () => (cached ??= createStyleSheet(css));
}

/** Returns the singleton constructable stylesheet for the 33 frozen --morning-* semantic token fallbacks. */
export const getTokenStyleSheet: () => KitStyleSheet = lazySheet(TOKEN_FALLBACK_CSS);
