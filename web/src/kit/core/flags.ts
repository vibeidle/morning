const forceFallbackFlag: boolean =
  typeof document !== "undefined" &&
  document.documentElement !== null &&
  document.documentElement.hasAttribute("data-mk-force-fallback");

/** Returns whether test-only fallback mode (<html data-mk-force-fallback>) was active at kit initialization. */
export function isForceFallback(): boolean {
  return forceFallbackFlag;
}
