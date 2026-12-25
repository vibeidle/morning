import { Page, PageHeader } from "@/components/layout/app-layout";
import { GeneralSettingsPanel } from "@/components/settings/general-panel";
import { useLocale } from "@/locales/runtime";
import { shellText } from "@/locales/workspace";

export default function AdminSystemPage() {
  useLocale();
  return (
    <Page width="settings">
      <PageHeader title={shellText("ShellGeneral")} />
      <GeneralSettingsPanel />
    </Page>
  );
}
