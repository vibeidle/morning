import { useEffect, useSyncExternalStore } from "react";
import { desktopTheme, hasLocalAdministrator, setDesktopTheme } from "./bridge";

export type ThemePreference = "light" | "dark" | "system";

const KEY = "morning-theme";
const listeners = new Set<() => void>();

function colorSchemeMedia() {
  return typeof window !== "undefined" && typeof window.matchMedia === "function"
    ? window.matchMedia("(prefers-color-scheme: dark)")
    : undefined;
}

function parsePreference(value: unknown): ThemePreference | undefined {
  if (value === "light" || value === "dark" || value === "system") return value;
  return undefined;
}

/** read falls back to the system theme when browser storage is unavailable. */
function read(): ThemePreference {
  try {
    const value = parsePreference(localStorage.getItem(KEY));
    if (value) return value;
  } catch {
  }
  return "system";
}

let current = read();
let desktopSynced = false;

function apply() {
  const dark = current === "dark" || (current === "system" && Boolean(colorSchemeMedia()?.matches));
  document.documentElement.classList.toggle("dark", dark);
  document.documentElement.style.colorScheme = dark ? "dark" : "light";
}

function storeLocal(value: ThemePreference) {
  try {
    localStorage.setItem(KEY, value);
  } catch {
  }
}

/** syncDesktopTheme aligns the Web preference with the persisted native desktop appearance file. */
export async function syncDesktopTheme(): Promise<void> {
  if (!hasLocalAdministrator()) return;
  try {
    const nativeValue = parsePreference(await desktopTheme());
    if (!nativeValue) return;
    current = nativeValue;
    storeLocal(nativeValue);
    apply();
    listeners.forEach((fn) => fn());
  } catch {
  }
}

/** setTheme applies the preference to this page and persists it to the desktop host when available. */
export function setTheme(value: ThemePreference) {
  current = value;
  storeLocal(value);
  apply();
  listeners.forEach((fn) => fn());
  if (hasLocalAdministrator()) {
    void setDesktopTheme(value)?.catch(() => {});
  }
}

function subscribe(fn: () => void) {
  listeners.add(fn);
  return () => listeners.delete(fn);
}

/** useTheme exposes the stored preference and keeps "system" in sync with the OS. */
export function useTheme(): [ThemePreference, (value: ThemePreference) => void] {
  const value = useSyncExternalStore(subscribe, () => current);
  useEffect(() => {
    apply();
    if (!desktopSynced && hasLocalAdministrator()) {
      desktopSynced = true;
      void syncDesktopTheme();
    }
    const onChange = () => current === "system" && apply();
    const media = colorSchemeMedia();
    media?.addEventListener("change", onChange);
    return () => media?.removeEventListener("change", onChange);
  }, []);
  return [value, setTheme];
}
