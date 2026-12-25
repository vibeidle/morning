import { Page, PageHeader } from "@/components/layout/app-layout";
import { ChannelsPanel } from "@/components/settings/channels-panel";
import { useSession } from "@/lib/auth";
import { channelsText } from "@/locales/channels";
import { useLocale } from "@/locales/runtime";
import { shellText } from "@/locales/workspace";

export default function ChannelsPage() {
  useLocale();
  const { isAdmin } = useSession();
  return (
    <Page width="settings">
      <PageHeader title={isAdmin ? shellText("ShellChannels") : channelsText.channels} />
      <ChannelsPanel />
    </Page>
  );
}
