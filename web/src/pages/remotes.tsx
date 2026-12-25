import { Page, PageHeader } from "@/components/layout/app-layout";
import { RemotesPanel } from "@/components/remotes/remotes-list-panel";
import { remotesChinese, remotesEnglish } from "@/locales/remotes";
import { useLocale } from "@/locales/runtime";

export default function RemotesPage() {
  const copy = useLocale() === "zh-Hans" ? remotesChinese : remotesEnglish;
  return (
    <Page width="settings">
      <PageHeader title={copy.title} />
      <RemotesPanel />
    </Page>
  );
}
