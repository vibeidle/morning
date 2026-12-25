import type { Locator } from "@playwright/test";

export function paintedText(container: Locator, text: string) {
  return container.evaluate((element, text) => {
    const walker = document.createTreeWalker(element, NodeFilter.SHOW_TEXT);
    for (let node = walker.nextNode(); node; node = walker.nextNode()) {
      const start = node.textContent!.indexOf(text);
      if (start < 0) continue;
      const range = document.createRange();
      range.setStart(node, start);
      range.setEnd(node, start + text.length);
      const rect = range.getBoundingClientRect(), owner = node.parentElement!;
      const hit = document.elementFromPoint(rect.x + rect.width / 2, rect.y + rect.height / 2);
      return {
        visible: rect.width > 0 && rect.height > 0 && owner.contains(hit) && owner.checkVisibility({ opacityProperty: true, visibilityProperty: true }),
        fontSize: parseFloat(getComputedStyle(owner).fontSize),
      };
    }
    return { visible: false, fontSize: 0 };
  }, text);
}
