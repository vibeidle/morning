// @vitest-environment jsdom
import { cleanup, fireEvent, render, screen, within } from "@testing-library/react";
import { useState } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { MCPBinding, MCPServer, MCPServerDetail } from "@/lib/api";
import { chooseLocale } from "@/locales/locale-state";
import { MCPBindingEditor } from "./binding-editor";
import { MCPBindingSummary } from "./binding-summary";

function makeServer(overrides: Partial<MCPServer> = {}): MCPServer {
  return {
    id: "mcp_kb",
    slug: "kb",
    name: "Knowledge Base",
    url: "https://kb.example.com/mcp",
    mode: "on_demand",
    headers: {},
    timeoutSeconds: 60,
    configVersion: 1,
    toolCount: 2,
    onDemandToolCount: 2,
    toolOverrideCount: 0,
    resourceCount: 0,
    resourceTemplateCount: 0,
    resourcesSupported: false,
    referenceCount: 0,
    lastSyncedAt: "2026-12-26T00:00:00Z",
    createdAt: "2026-12-26T00:00:00Z",
    updatedAt: "2026-12-26T00:00:00Z",
    ...overrides,
  };
}

function makeDetail(overrides: Partial<MCPServerDetail> = {}): MCPServerDetail {
  return {
    ...makeServer(),
    toolModes: {},
    tools: [
      { name: "kb_search", description: "Search docs", effectiveMode: "on_demand" },
      { name: "doc_write", description: "Write docs", effectiveMode: "on_demand" },
    ],
    resources: [],
    resourceTemplates: [],
    bots: [],
    automations: [],
    ...overrides,
  };
}

function StatefulEditor({
  initial,
  servers,
  details,
  inheritedBindings,
}: {
  initial: MCPBinding[];
  servers: MCPServer[];
  details: ReadonlyMap<string, MCPServerDetail>;
  inheritedBindings?: MCPBinding[];
}) {
  const [value, setValue] = useState<MCPBinding[]>(initial);
  return (
    <MCPBindingEditor
      value={value}
      onChange={setValue}
      servers={servers}
      serverDetails={details}
      inheritedBindings={inheritedBindings}
      onManageServersHref="/ai/mcp"
    />
  );
}

describe("MCPBindingEditor", () => {
  beforeEach(() => chooseLocale("en"));
  afterEach(() => {
    cleanup();
    vi.restoreAllMocks();
  });

  it("U-5: shows stale bound tool with warning and individual remove button without blocking save", () => {
    const server = makeServer();
    const detail = makeDetail({
      tools: [{ name: "new_search", effectiveMode: "on_demand" }],
    });
    const onChange = vi.fn();

    render(
      <MCPBindingEditor
        value={[{ serverID: server.id, allTools: false, tools: ["old_search", "new_search"] }]}
        onChange={onChange}
        servers={[server]}
        serverDetails={new Map([[server.id, detail]])}
      />,
    );

    expect(screen.getByText("old_search")).toBeTruthy();
    expect(screen.getByText("No longer available")).toBeTruthy();
    expect(screen.queryByText("Select at least 1 tool.")).toBeNull();

    fireEvent.click(screen.getByRole("button", { name: "Remove old_search" }));
    expect(onChange).toHaveBeenCalledWith([
      { serverID: server.id, allTools: false, tools: ["new_search"] },
    ]);
  });

  it("U-6: shows cannot-verify notice for unsynced server and never marks bound tools stale", () => {
    const server = makeServer({ lastSyncedAt: undefined, toolCount: 0, onDemandToolCount: 0 });
    const detail = makeDetail({ lastSyncedAt: undefined, tools: [] });

    render(
      <MCPBindingEditor
        value={[{ serverID: server.id, allTools: false, tools: ["kb_search"] }]}
        onChange={() => {}}
        servers={[server]}
        serverDetails={new Map([[server.id, detail]])}
      />,
    );

    expect(screen.getByText(/has not synced its tool list yet/i)).toBeTruthy();
    expect(screen.queryByText("No longer available")).toBeNull();
    expect(screen.queryByText("May no longer be available")).toBeNull();
    expect(screen.getByText("kb_search")).toBeTruthy();
  });

  it("U-12: marks bound tool overridden to disabled as turned off on server and excludes it from selectable checklist", () => {
    const server = makeServer({ onDemandToolCount: 1, toolOverrideCount: 1 });
    const detail = makeDetail({
      toolModes: { kb_search: "disabled" },
      tools: [
        { name: "kb_search", overrideMode: "disabled", effectiveMode: "disabled" },
        { name: "doc_write", effectiveMode: "on_demand" },
      ],
    });

    render(
      <MCPBindingEditor
        value={[{ serverID: server.id, allTools: false, tools: ["kb_search"] }]}
        onChange={() => {}}
        servers={[server]}
        serverDetails={new Map([[server.id, detail]])}
      />,
    );

    expect(screen.getByText("Turned off on the server")).toBeTruthy();
    const checkboxes = screen.getAllByRole("checkbox");
    expect(checkboxes).toHaveLength(1);
    expect(screen.getByRole("checkbox", { name: /doc_write/ })).toBeTruthy();
    expect(screen.queryByRole("checkbox", { name: /kb_search/ })).toBeNull();
  });

  it("U-13: lists enabled server with 1 on_demand override in Add server menu and shows only that 1 tool", () => {
    const server = makeServer({
      id: "mcp_bitable",
      slug: "bitable",
      name: "Feishu Bitable",
      mode: "enabled",
      toolCount: 2,
      onDemandToolCount: 1,
      toolOverrideCount: 1,
    });
    const detail = makeDetail({
      ...server,
      toolModes: { update_record: "on_demand" },
      tools: [
        { name: "list_records", effectiveMode: "enabled" },
        { name: "update_record", overrideMode: "on_demand", effectiveMode: "on_demand" },
      ],
    });

    render(
      <StatefulEditor
        initial={[]}
        servers={[server]}
        details={new Map([[server.id, detail]])}
      />,
    );

    fireEvent.pointerDown(screen.getByRole("button", { name: /Add server/i }));
    const item = screen.getByRole("menuitem", { name: /Feishu Bitable/i });
    fireEvent.click(item);

    fireEvent.click(screen.getByRole("radio", { name: "Selected tools" }));

    const checkboxes = screen.getAllByRole("checkbox");
    expect(checkboxes).toHaveLength(1);
    expect(screen.getByRole("checkbox", { name: /update_record/ })).toBeTruthy();
    expect(screen.queryByRole("checkbox", { name: /list_records/ })).toBeNull();
    expect(screen.getByRole("alert").textContent).toContain("Select at least 1 tool.");
  });

  it("renders inherited Bot tools as checked, disabled, and tagged with Bot bound in Automation mode", () => {
    const server = makeServer();
    const detail = makeDetail();
    const onChange = vi.fn();

    render(
      <MCPBindingEditor
        value={[{ serverID: server.id, allTools: false, tools: ["doc_write"] }]}
        inheritedBindings={[{ serverID: server.id, allTools: false, tools: ["kb_search"] }]}
        onChange={onChange}
        servers={[server]}
        serverDetails={new Map([[server.id, detail]])}
      />,
    );

    const inheritedCheckbox = screen.getByRole("checkbox", { name: /kb_search/ });
    expect(inheritedCheckbox.getAttribute("data-state")).toBe("checked");
    expect(inheritedCheckbox.hasAttribute("disabled")).toBe(true);

    const ruleCheckbox = screen.getByRole("checkbox", { name: /doc_write/ });
    expect(ruleCheckbox.getAttribute("data-state")).toBe("checked");
    expect(ruleCheckbox.hasAttribute("disabled")).toBe(false);

    const card = document.querySelector<HTMLElement>(`[data-mcp-binding-card="${server.id}"]`)!;
    expect(within(card).getByText("Bot bound")).toBeTruthy();
  });
});

describe("MCPBindingSummary", () => {
  beforeEach(() => chooseLocale("en"));
  afterEach(() => cleanup());

  it("summarizes effective tools, sources, resource access, inheriting rules, and excludes disabled/unsynced servers", () => {
    const activeServer = makeServer({
      id: "mcp_kb",
      name: "Knowledge Base",
      mode: "on_demand",
      resourcesSupported: true,
      toolCount: 3,
      onDemandToolCount: 2,
    });
    const disabledServer = makeServer({
      id: "mcp_off",
      slug: "off",
      name: "Disabled Server",
      mode: "disabled",
      toolCount: 5,
      onDemandToolCount: 5,
    });
    const unsyncedServer = makeServer({
      id: "mcp_unsynced",
      slug: "unsynced",
      name: "Unsynced Server",
      mode: "on_demand",
      lastSyncedAt: undefined,
      toolCount: 4,
      onDemandToolCount: 4,
    });

    const activeDetail = makeDetail({
      ...activeServer,
      toolModes: { public_ping: "enabled" },
      tools: [
        { name: "public_ping", overrideMode: "enabled", effectiveMode: "enabled" },
        { name: "kb_search", effectiveMode: "on_demand" },
        { name: "doc_write", effectiveMode: "on_demand" },
      ],
    });

    render(
      <MCPBindingSummary
        bindings={[
          { serverID: activeServer.id, allTools: true },
          { serverID: disabledServer.id, allTools: true },
          { serverID: unsyncedServer.id, allTools: true },
        ]}
        inheritedBindings={[{ serverID: activeServer.id, allTools: false, tools: ["kb_search"] }]}
        inheritedLabel="Customer Support"
        currentSourceLabel="Rule"
        servers={[activeServer, disabledServer, unsyncedServer]}
        serverDetails={new Map([[activeServer.id, activeDetail]])}
        inheritingAutomations={[{ id: "auto_1", name: "Daily Triage" }]}
        permissionMode="read_only"
      />,
    );

    expect(screen.getAllByText("3 tools")).toHaveLength(2);
    expect(screen.getByText("Knowledge Base")).toBeTruthy();
    expect(screen.getByText("On + Customer Support + Rule")).toBeTruthy();
    expect(screen.getByText("Can read resources from 1 servers")).toBeTruthy();
    expect(screen.getByText("Daily Triage")).toBeTruthy();
    expect(screen.getByText(/Read-only permission blocks MCP tool calls/i)).toBeTruthy();
    expect(screen.queryByText("Disabled Server")).toBeNull();
    expect(screen.queryByText("Unsynced Server")).toBeNull();
  });
});
