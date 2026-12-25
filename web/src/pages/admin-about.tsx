import { Page, PageHeader } from "@/components/layout/app-layout";
import { AboutSettingsPanel } from "@/components/settings/about-panel";
import { useLocale } from "@/locales/runtime";
import { shellText } from "@/locales/workspace";

export default function AdminAboutPage() {
  useLocale();
  return (
    <Page width="settings">
      <PageHeader title={shellText("ShellAbout")} />
      <AboutSettingsPanel />
    </Page>
  );
}
