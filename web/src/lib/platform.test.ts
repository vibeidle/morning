// @vitest-environment jsdom
import { afterEach, describe, expect, it } from "vitest";
import {
  altKeyLabel,
  isMacPlatform,
  isPrimaryModifier,
  modKeyCap,
  modKeyLabel,
  modShortcut,
} from "./platform";
import { HOST_SHORTCUT_EVENTS, hostShortcutEventInit } from "./view-bridge/validators";

const originalPlatform = Object.getOwnPropertyDescriptor(window.navigator, "platform");
const originalUserAgentData = Object.getOwnPropertyDescriptor(window.navigator, "userAgentData");

function mockPlatform(platform: string) {
  Object.defineProperty(window.navigator, "userAgentData", {
    configurable: true,
    value: undefined,
  });
  Object.defineProperty(window.navigator, "platform", {
    configurable: true,
    value: platform,
  });
}

afterEach(() => {
  if (originalPlatform) {
    Object.defineProperty(window.navigator, "platform", originalPlatform);
  } else {
    delete (window.navigator as unknown as Record<string, unknown>).platform;
  }
  if (originalUserAgentData) {
    Object.defineProperty(window.navigator, "userAgentData", originalUserAgentData);
  } else {
    delete (window.navigator as unknown as Record<string, unknown>).userAgentData;
  }
});

describe("platform shortcut helpers", () => {
  it("reports Windows/non-macOS modifier checks and labels", () => {
    mockPlatform("Win32");
    expect(isMacPlatform()).toBe(false);
    expect(isPrimaryModifier({ ctrlKey: true, metaKey: false })).toBe(true);
    expect(isPrimaryModifier({ ctrlKey: false, metaKey: true })).toBe(false);
    expect(isPrimaryModifier({ ctrlKey: true, metaKey: true })).toBe(false);
    expect(isPrimaryModifier({ ctrlKey: false, metaKey: false })).toBe(false);
    expect(modKeyLabel()).toBe("Ctrl+");
    expect(modKeyCap()).toBe("Ctrl");
    expect(altKeyLabel()).toBe("Alt+");
    expect(modShortcut("K")).toBe("Ctrl+K");
    expect(modShortcut("↵")).toBe("Ctrl+↵");
  });

  it("reports macOS modifier checks and symbols", () => {
    mockPlatform("MacIntel");
    expect(isMacPlatform()).toBe(true);
    expect(isPrimaryModifier({ ctrlKey: false, metaKey: true })).toBe(true);
    expect(isPrimaryModifier({ ctrlKey: true, metaKey: false })).toBe(false);
    expect(isPrimaryModifier({ ctrlKey: true, metaKey: true })).toBe(false);
    expect(isPrimaryModifier({ ctrlKey: false, metaKey: false })).toBe(false);
    expect(modKeyLabel()).toBe("⌘");
    expect(modKeyCap()).toBe("⌘");
    expect(altKeyLabel()).toBe("⌥");
    expect(modShortcut("K")).toBe("⌘K");
    expect(modShortcut("↵")).toBe("⌘↵");
  });

  it("synthesizes Ctrl-based HOST_SHORTCUT_EVENTS on Windows and Meta-based on macOS", () => {
    const shortcuts = Object.keys(HOST_SHORTCUT_EVENTS) as Array<keyof typeof HOST_SHORTCUT_EVENTS>;

    mockPlatform("Win32");
    for (const shortcut of shortcuts) {
      const init = hostShortcutEventInit(shortcut);
      expect(init.ctrlKey).toBe(true);
      expect(init.metaKey).toBe(false);
    }
    expect(hostShortcutEventInit("mod+shift+\\")).toEqual({
      key: "\\",
      code: "Backslash",
      metaKey: false,
      ctrlKey: true,
      shiftKey: true,
      altKey: false,
    });

    mockPlatform("MacIntel");
    for (const shortcut of shortcuts) {
      const init = hostShortcutEventInit(shortcut);
      expect(init.metaKey).toBe(true);
      expect(init.ctrlKey).toBe(false);
    }
    expect(hostShortcutEventInit("mod+shift+\\")).toEqual({
      key: "\\",
      code: "Backslash",
      metaKey: true,
      ctrlKey: false,
      shiftKey: true,
      altKey: false,
    });
  });
});
