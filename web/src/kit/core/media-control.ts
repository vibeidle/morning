/** Traverses root (default document) and all open Shadow DOM trees to pause every <video>, <audio>, <mk-media>, and <mk-lightbox>. */
export function pauseAllMedia(root?: ParentNode | null): number {
  const start: ParentNode | null = root ?? (typeof document !== "undefined" ? document : null);
  if (!start) return 0;

  let pausedCount = 0;
  const visited = new Set<Node>();
  const stack: ParentNode[] = [start];

  while (stack.length > 0) {
    const current = stack.pop()!;
    if (visited.has(current)) continue;
    visited.add(current);

    if (current instanceof Element && current.shadowRoot) {
      stack.push(current.shadowRoot);
    }

    const elements = current.querySelectorAll("*");
    for (const el of elements) {
      if (el instanceof HTMLMediaElement) {
        if (!el.paused) {
          try {
            el.pause();
            pausedCount += 1;
          } catch {}
        }
      } else {
        const tag = el.tagName.toLowerCase();
        if (tag === "video" || tag === "audio") {
          const media = el as HTMLMediaElement;
          if (typeof media.pause === "function" && !media.paused) {
            try {
              media.pause();
              pausedCount += 1;
            } catch {}
          }
        }
      }
      if (el.shadowRoot && !visited.has(el.shadowRoot)) {
        stack.push(el.shadowRoot);
      }
    }
  }

  return pausedCount;
}
