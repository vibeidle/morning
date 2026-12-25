import { Page, PageHeader } from "@/components/layout/app-layout";
import { NetworkSettingsPanel } from "@/components/settings/general-panel";
import { useLocale } from "@/locales/runtime";
import { shellText } from "@/locales/workspace";

export default function AdminNetworkPage() {
  useLocale();
  return (
    <Page width="settings">
      <PageHeader title={shellText("ShellGateway")} />
      <NetworkSettingsPanel />
    </Page>
  );
}
