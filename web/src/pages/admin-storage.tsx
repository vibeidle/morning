import { Page, PageHeader } from "@/components/layout/app-layout";
import { StoragePanel } from "@/components/settings/security-panel";
import { adminStorageChinese, adminStorageEnglish } from "@/locales/admin-storage";
import { useLocale } from "@/locales/runtime";

export default function AdminStoragePage() {
  const copy = useLocale() === "zh-Hans" ? adminStorageChinese : adminStorageEnglish;
  return (
    <Page width="settings">
      <PageHeader title={copy.title} />
      <StoragePanel />
    </Page>
  );
}
