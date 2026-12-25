// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

beforeEach(() => {
  localStorage.clear();
  document.documentElement.className = "";
  document.documentElement.style.colorScheme = "";
  delete window.morningBridge;
  delete window.mygo;
  vi.stubGlobal("matchMedia", vi.fn(() => ({
    matches: false,
    addEventListener: vi.fn(),
    removeEventListener: vi.fn(),
  })));
});

afterEach(() => {
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
  delete window.morningBridge;
  delete window.mygo;
});

describe("theme synchronization", () => {
  it("sets both .dark class and documentElement.style.colorScheme", async () => {
    vi.resetModules();
    const { setTheme } = await import("./theme");
    setTheme("dark");
    expect(document.documentElement.classList.contains("dark")).toBe(true);
    expect(document.documentElement.style.colorScheme).toBe("dark");
    expect(localStorage.getItem("morning-theme")).toBe("dark");

    setTheme("light");
    expect(document.documentElement.classList.contains("dark")).toBe(false);
    expect(document.documentElement.style.colorScheme).toBe("light");
    expect(localStorage.getItem("morning-theme")).toBe("light");
  });

  it("calls WebBridge.SetTheme and syncs native theme when running in desktop app", async () => {
    vi.resetModules();
    const call = vi.fn(async (method: string) => (method === "WebBridge.Theme" ? "dark" : undefined));
    vi.stubGlobal("morningBridge", { version: 1, localAdministrator: true });
    vi.stubGlobal("mygo", { call });

    const { setTheme, syncDesktopTheme } = await import("./theme");
    await syncDesktopTheme();
    expect(call).toHaveBeenCalledWith("WebBridge.Theme");
    expect(document.documentElement.classList.contains("dark")).toBe(true);
    expect(document.documentElement.style.colorScheme).toBe("dark");
    expect(localStorage.getItem("morning-theme")).toBe("dark");

    setTheme("light");
    expect(call).toHaveBeenCalledWith("WebBridge.SetTheme", "light");
    expect(document.documentElement.style.colorScheme).toBe("light");
  });
});
