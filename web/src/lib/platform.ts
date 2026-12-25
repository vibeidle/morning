/** Detects whether the current host platform uses macOS modifier keys and symbols. */
export function isMacPlatform(): boolean {
  if (typeof navigator === "undefined") return false;
  const platform =
    (navigator as Navigator & { userAgentData?: { platform?: string } }).userAgentData?.platform ??
    navigator.platform ??
    navigator.userAgent;
  return /mac|iphone|ipad|ipod/i.test(platform);
}

/** Reports whether the host platform's primary shortcut modifier (Cmd on macOS, Ctrl elsewhere) is pressed exclusively. */
export function isPrimaryModifier(event: Pick<KeyboardEvent | MouseEvent, "metaKey" | "ctrlKey">): boolean {
  return isMacPlatform() ? event.metaKey && !event.ctrlKey : event.ctrlKey && !event.metaKey;
}

/** Returns the primary modifier prefix for inline shortcut labels ("⌘" on macOS, "Ctrl+" elsewhere). */
export function modKeyLabel(): string {
  return isMacPlatform() ? "⌘" : "Ctrl+";
}

/** Returns the primary modifier keycap label ("⌘" on macOS, "Ctrl" elsewhere). */
export function modKeyCap(): string {
  return isMacPlatform() ? "⌘" : "Ctrl";
}

/** Returns the Alt/Option modifier prefix for inline shortcut labels ("⌥" on macOS, "Alt+" elsewhere). */
export function altKeyLabel(): string {
  return isMacPlatform() ? "⌥" : "Alt+";
}

/** Formats a primary-modifier shortcut chord (e.g. "⌘K" on macOS or "Ctrl+K" on Windows/Linux). */
export function modShortcut(key: string): string {
  return `${modKeyLabel()}${key}`;
}
