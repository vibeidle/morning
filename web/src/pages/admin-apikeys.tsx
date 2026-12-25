import { Page, PageHeader } from "@/components/layout/app-layout";
import { APIKeysPanel } from "@/components/settings/api-keys-panel";
import { adminAPIKeysChinese, adminAPIKeysEnglish } from "@/locales/admin-apikeys";
import { useLocale } from "@/locales/runtime";

export default function AdminAPIKeysPage() {
  const copy = useLocale() === "zh-Hans" ? adminAPIKeysChinese : adminAPIKeysEnglish;
  return (
    <Page width="settings" className="gap-3">
      <PageHeader title={copy.title} />
      <APIKeysPanel />
    </Page>
  );
}
