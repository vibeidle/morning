import { Page, PageHeader } from "@/components/layout/app-layout";
import { MCPServersPanel } from "@/components/mcp/servers-panel";
import { mcpText } from "@/locales/mcp";
import { useLocale } from "@/locales/runtime";

export default function MCPServersPage() {
  useLocale();
  return (
    <Page width="settings">
      <PageHeader title={mcpText.pageTitle} />
      <MCPServersPanel />
    </Page>
  );
}
