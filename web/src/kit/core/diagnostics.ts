/** Scans root for undefined mk-* custom elements and logs one error per distinct tag for host diagnostics. */
export function scanUndefinedMkElements(build: string, root: ParentNode = document): string[] {
  const seen = new Set<string>();
  let nodes: NodeListOf<Element>;
  try {
    nodes = root.querySelectorAll(":not(:defined)");
  } catch {
    return [];
  }
  for (const el of nodes) {
    const tag = el.localName.toLowerCase();
    if (!tag.startsWith("mk-") || seen.has(tag)) continue;
    seen.add(tag);
    console.error(`morning-kit: <${tag}> is not available in this Morning (build ${build})`);
  }
  return [...seen];
}

/** Schedules a one-shot DOMContentLoaded scan for unknown mk-* custom elements. */
export function scheduleUndefinedDiagnostics(build: string): void {
  if (typeof document === "undefined") return;
  if (document.readyState === "loading") {
    document.addEventListener(
      "DOMContentLoaded",
      () => {
        scanUndefinedMkElements(build);
      },
      { once: true },
    );
  } else {
    scanUndefinedMkElements(build);
  }
}
