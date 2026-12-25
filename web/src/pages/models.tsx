import { Page, PageHeader } from "@/components/layout/app-layout";
import { ModelsPanel } from "@/components/settings/models-panel";
import { useLocale } from "@/locales/runtime";
import { shellText } from "@/locales/workspace";

export default function ModelsPage() {
  useLocale();
  return (
    <Page width="settings">
      <PageHeader title={shellText("ShellModels")} />
      <ModelsPanel />
    </Page>
  );
}
