import { useParams, useSearch } from "@tanstack/react-router";
import { MCPServerDetailPanel } from "@/components/mcp/server-detail";
import { MCPServerResourcesPanel } from "@/components/mcp/server-resources-panel";
import { MCPServerToolsPanel } from "@/components/mcp/server-tools-panel";

export default function MCPServerDetailPage() {
  const { serverID } = useParams({ strict: false }) as { serverID: string };
  return <MCPServerDetailPanel serverID={serverID} />;
}

export function MCPServerToolsPage() {
  const { serverID } = useParams({ strict: false }) as { serverID: string };
  const search = useSearch({ strict: false }) as { tool?: string };
  return <MCPServerToolsPanel serverID={serverID} initialTool={search.tool} />;
}

export function MCPServerResourcesPage() {
  const { serverID } = useParams({ strict: false }) as { serverID: string };
  return <MCPServerResourcesPanel serverID={serverID} />;
}
