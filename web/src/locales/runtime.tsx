import { createContext, useContext, useSyncExternalStore, type ReactNode } from "react";
import { localeSnapshot, subscribeLocale, type WebLocale } from "./locale-state";

const LocaleContext = createContext<WebLocale>(localeSnapshot());

export function useLocale(): WebLocale {
  return useSyncExternalStore(subscribeLocale, localeSnapshot);
}

export function LocaleProvider({ children }: { children: ReactNode }) {
  const locale = useLocale();
  return <LocaleContext.Provider value={locale}>{children}</LocaleContext.Provider>;
}

export function useLocaleContext(): WebLocale {
  return useContext(LocaleContext);
}
