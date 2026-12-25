import { useParams, useSearch } from "@tanstack/react-router";
import { Page } from "@/components/layout/app-layout";
import { RemoteDetailPanel } from "@/components/remotes/remote-detail-panel";

export default function RemoteDetailPage() {
  const { remoteID } = useParams({ strict: false }) as { remoteID: string };
  const search = useSearch({ strict: false }) as { tab?: "offered" | "shared" };
  return (
    <Page width="settings">
      <RemoteDetailPanel remoteID={remoteID} initialTab={search.tab === "shared" ? "shared" : "offered"} />
    </Page>
  );
}
