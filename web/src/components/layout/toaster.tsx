import { Toaster } from "sonner";
import { useTheme } from "@/lib/theme";
import { useLocaleContext } from "@/locales/runtime";
import { shellText } from "@/locales/workspace";

export function ThemedToaster() {
  const [theme] = useTheme();
  useLocaleContext();
  return (
    <Toaster
      theme={theme}
      position="bottom-right"
      closeButton
      richColors
      duration={4000}
      containerAriaLabel={shellText("ShellNotifications")}
      toastOptions={{ closeButtonAriaLabel: shellText("Close") }}
    />
  );
}
