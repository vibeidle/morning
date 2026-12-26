import { MCPResourcesSection } from "@/components/mcp/resources-section";
import { MCPServerDetailShell } from "@/components/mcp/server-detail-shell";

/**
 * MCPServerResourcesPanel renders the dedicated /ai/mcp/$serverID/resources subpage inside MCPServerDetailShell.
 */
export function MCPServerResourcesPanel({ serverID }: { serverID: string }) {
  return (
    <MCPServerDetailShell serverID={serverID} activeTab="resources">
      {({ detail }) => <MCPResourcesSection detail={detail} />}
    </MCPServerDetailShell>
  );
}
