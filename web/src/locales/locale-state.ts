export type WebLocale = "en" | "zh-Hans";
const STORAGE_KEY = "morning-locale";
const listeners = new Set<() => void>();
type NativeLocaleBridge = {
  locale?: string;
  on?: (event: string, callback: (event: { locale?: string }) => void) => () => void;
  call?: (method: string, ...args: unknown[]) => Promise<unknown>;
};
function nativeBridge(): NativeLocaleBridge | undefined {
  return globalThis.window?.mygo as NativeLocaleBridge | undefined;
}
export const native = nativeBridge();

function supported(tag: string): WebLocale | undefined {
  if (/^zh(?:-|$)/i.test(tag)) return "zh-Hans";
  if (/^en(?:-|$)/i.test(tag)) return "en";
  return undefined;
}

function manualChoice(): WebLocale | undefined {
  try {
    const value = localStorage.getItem(STORAGE_KEY);
    return value === "en" || value === "zh-Hans" ? value : undefined;
  } catch {
    return undefined;
  }
}

export function getLocale(): WebLocale {
  const manual = manualChoice();
  if (manual) return manual;
  const bridge = nativeBridge();
  if (bridge) return supported(bridge.locale ?? "") ?? "en";
  try {
    for (const language of navigator.languages) {
      const match = supported(language);
      if (match) return match;
    }
  } catch {
    return "zh-Hans";
  }
  return "en";
}

let current = getLocale();
const setDocumentLanguage = () => {
  if (typeof document !== "undefined") document.documentElement.lang = current === "zh-Hans" ? "zh-CN" : "en";
};
setDocumentLanguage();
export const localeSnapshot = () => current;
const notify = () => {
  current = getLocale();
  setDocumentLanguage();
  listeners.forEach(listener => listener());
};
export const subscribeLocale = (listener: () => void) => {
  listeners.add(listener);
  return () => listeners.delete(listener);
};

globalThis.window?.addEventListener("storage", event => {
  if (event.key === STORAGE_KEY) notify();
});
globalThis.window?.addEventListener("languagechange", notify);
native?.on?.("mygo:locale", () => {
  current = supported(native.locale ?? "") ?? "en";
  setDocumentLanguage();
  listeners.forEach(listener => listener());
});

export function chooseLocale(locale: "" | WebLocale): Promise<void> | void {
  const bridge = nativeBridge();
  if (bridge?.call) {
    return bridge.call("WebBridge.SetLocale", locale).then(() => {
      current = getLocale();
      setDocumentLanguage();
      listeners.forEach(listener => listener());
    });
  }
  try {
    if (locale) localStorage.setItem(STORAGE_KEY, locale);
    else localStorage.removeItem(STORAGE_KEY);
  } catch {
  }
  notify();
}
