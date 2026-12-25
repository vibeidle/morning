import type { KitStyleSheet } from "./tokens";

/** Applies shared constructable stylesheets to a shadow root, falling back to <style> elements when unsupported. */
export function applyShadowStyles(root: ShadowRoot, styles: readonly KitStyleSheet[]): void {
  const sheets: CSSStyleSheet[] = [];
  const fallbackCSS: string[] = [];
  for (const item of styles) {
    if (typeof item === "string") {
      fallbackCSS.push(item);
    } else {
      sheets.push(item);
    }
  }
  if (sheets.length > 0 && "adoptedStyleSheets" in root) {
    try {
      root.adoptedStyleSheets = sheets;
    } catch {
      for (const sheet of sheets) {
        const rules: string[] = [];
        for (let i = 0; i < sheet.cssRules.length; i += 1) {
          rules.push(sheet.cssRules[i].cssText);
        }
        fallbackCSS.push(rules.join("\n"));
      }
    }
  }
  for (const css of fallbackCSS) {
    const style = document.createElement("style");
    style.textContent = css;
    root.append(style);
  }
}

/** Base class for Shadow DOM morning-kit Custom Elements with open root styling and automatic disconnect cleanup. */
export abstract class MkElement extends HTMLElement {
  #cleanups: Array<() => void> = [];

  /** Attaches an open shadow root and installs shared stylesheets via adoptedStyleSheets or <style> fallback. */
  protected attachKitShadow(styles: readonly KitStyleSheet[], init?: Partial<ShadowRootInit>): ShadowRoot {
    const root = this.attachShadow({ mode: "open", ...init });
    applyShadowStyles(root, styles);
    return root;
  }

  /** Registers a cleanup callback that runs automatically in disconnectedCallback. */
  protected track(cleanup: () => void): () => void {
    let active = true;
    const dispose = (): void => {
      if (!active) return;
      active = false;
      const idx = this.#cleanups.indexOf(dispose);
      if (idx >= 0) this.#cleanups.splice(idx, 1);
      cleanup();
    };
    this.#cleanups.push(dispose);
    return dispose;
  }

  /** Executes and clears all tracked cleanups in reverse registration order. */
  protected runCleanups(): void {
    while (this.#cleanups.length > 0) {
      const dispose = this.#cleanups.pop();
      if (dispose) dispose();
    }
  }

  disconnectedCallback(): void {
    this.runCleanups();
  }
}
