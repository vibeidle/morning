import { Page, PageHeader } from "@/components/layout/app-layout";
import { ToolsPanel } from "@/components/settings/tools-panel";
import { useLocale } from "@/locales/runtime";
import { toolsChinese, toolsEnglish } from "@/locales/tools";

export default function ToolsPage() {
  const text = useLocale() === "zh-Hans" ? toolsChinese : toolsEnglish;
  return (
    <Page width="settings">
      <PageHeader title={text.title} />
      <ToolsPanel />
    </Page>
  );
}
