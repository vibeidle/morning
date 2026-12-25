import { Moon, Sun } from "lucide-react";
import { useSyncExternalStore } from "react";
import { Button } from "@/components/ui/button";
import { DropdownMenu, DropdownMenuContent, DropdownMenuLabel, DropdownMenuRadioGroup, DropdownMenuRadioItem, DropdownMenuTrigger } from "@/components/ui/menu";
import { useTheme, type ThemePreference } from "@/lib/theme";
import { shellText } from "@/locales/workspace";

const systemDark = () => typeof window !== "undefined" && typeof window.matchMedia === "function" && window.matchMedia("(prefers-color-scheme: dark)").matches;
const subscribeSystemTheme = (update: () => void) => {
  if (typeof window === "undefined" || typeof window.matchMedia !== "function") return () => {};
  const media = window.matchMedia("(prefers-color-scheme: dark)");
  media.addEventListener("change", update);
  return () => media.removeEventListener("change", update);
};

export function ThemeMenu({ preference }: { preference?: ReturnType<typeof useTheme> } = {}) {
  const local = useTheme();
  const [theme, setTheme] = preference ?? local;
  const dark = useSyncExternalStore(subscribeSystemTheme, systemDark);
  const Icon = (theme === "system" ? dark : theme === "dark") ? Moon : Sun;
  return (
    <DropdownMenu>
      <DropdownMenuTrigger asChild>
        <Button variant="ghost" size="icon-sm" className="size-7" aria-label={shellText("ShellSwitchAppearance")} title={shellText("ShellSwitchAppearance")}>
          <Icon className="icon-size-standard icon-muted" />
        </Button>
      </DropdownMenuTrigger>
      <DropdownMenuContent align="end">
        <DropdownMenuLabel>{shellText("ShellAppearance")}</DropdownMenuLabel>
        <DropdownMenuRadioGroup value={theme} onValueChange={(v) => setTheme(v as ThemePreference)}>
          <DropdownMenuRadioItem value="light">{shellText("ShellLight")}</DropdownMenuRadioItem>
          <DropdownMenuRadioItem value="dark">{shellText("ShellDark")}</DropdownMenuRadioItem>
          <DropdownMenuRadioItem value="system">{shellText("ShellFollowSystem")}</DropdownMenuRadioItem>
        </DropdownMenuRadioGroup>
      </DropdownMenuContent>
    </DropdownMenu>
  );
}
