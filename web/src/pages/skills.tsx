import { Page, PageHeader } from "@/components/layout/app-layout";
import { SkillsPanel, resourceIDPattern } from "@/components/settings/skills-panel";
import { useLocale } from "@/locales/runtime";
import { skillsChinese, skillsEnglish } from "@/locales/skills";

export { resourceIDPattern };

export default function SkillsPage() {
  const text = useLocale() === "zh-Hans" ? skillsChinese : skillsEnglish;
  return (
    <Page width="settings">
      <PageHeader
        title={text.title}
      />
      <SkillsPanel />
    </Page>
  );
}
