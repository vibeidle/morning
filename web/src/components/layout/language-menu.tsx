import { Languages } from "lucide-react";
import { useEffect, useState } from "react";
import { Button } from "@/components/ui/button";
import { DropdownMenu, DropdownMenuContent, DropdownMenuLabel, DropdownMenuRadioGroup, DropdownMenuRadioItem, DropdownMenuTrigger } from "@/components/ui/menu";
import { chooseLocale, type WebLocale } from "@/locales/locale-state";
import { useLocaleContext } from "@/locales/runtime";
import { shellText } from "@/locales/workspace";

type NativeLocaleBridge = {
  locale?: string;
  call?: (method: string, ...args: unknown[]) => Promise<unknown>;
  on?: (event: string, callback: (event: { locale?: string }) => void) => () => void;
};

function readStoredLocaleChoice(): "" | WebLocale {
  try {
    return (localStorage.getItem("morning-locale") as "" | WebLocale | null) ?? "";
  } catch {
    return "";
  }
}

export function useLocaleChoice() {
  useLocaleContext();
  const [value, setValue] = useState<"" | WebLocale>(readStoredLocaleChoice);
  const native = window.mygo as NativeLocaleBridge | undefined;

  useEffect(() => {
    if (!native?.call) return;
    void native.call("WebBridge.LocaleChoice").then(choice => setValue(choice as "" | WebLocale));
    return native.on?.("mygo:locale", () => {
      void native.call!("WebBridge.LocaleChoice").then(choice => setValue(choice as "" | WebLocale));
    });
  }, [native]);

  const selectLocale = (selected: "" | WebLocale) => {
    if (selected === value) return;
    if (native?.call) {
      void Promise.resolve(chooseLocale(selected)).finally(() => {
        void native.call?.("WebBridge.LocaleChoice").then(choice => setValue(choice as "" | WebLocale));
      });
      return;
    }
    setValue(selected);
    chooseLocale(selected);
  };

  return { value, selectLocale };
}

export function LanguageMenu({ changeLabel }: { changeLabel?: string } = {}) {
  const { value, selectLocale } = useLocaleChoice();
  return <DropdownMenu>
    <DropdownMenuTrigger asChild><Button variant="ghost" size="icon-sm" className="size-6" aria-label={changeLabel ?? shellText("ShellLanguage")} title={changeLabel ?? shellText("ShellLanguage")}><Languages className="icon-size-standard icon-muted" /></Button></DropdownMenuTrigger>
    <DropdownMenuContent align="end">
      <DropdownMenuLabel>{shellText("ShellLanguage")}</DropdownMenuLabel>
      <DropdownMenuRadioGroup value={value} onValueChange={(next) => selectLocale(next as "" | WebLocale)}>
        <DropdownMenuRadioItem value="">{shellText("ShellFollowSystem")}</DropdownMenuRadioItem>
        <DropdownMenuRadioItem value="en">English</DropdownMenuRadioItem>
        <DropdownMenuRadioItem value="zh-Hans">简体中文</DropdownMenuRadioItem>
      </DropdownMenuRadioGroup>
    </DropdownMenuContent>
  </DropdownMenu>;
}
