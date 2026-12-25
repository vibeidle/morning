// @vitest-environment jsdom
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, render, screen } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { client, type Channel } from "@/lib/api";
import { chooseLocale } from "@/locales/locale-state";
import { ContactProfile, GroupProfile } from "./directory-profiles";

const panelPropsCalls: Array<{
  identityURI?: string;
  source?: { channelID: string; kind: "contact" | "group"; contactID?: string; groupID?: string };
  channelID?: string;
  channelType?: string;
}> = [];

vi.mock("@/components/plugins/entity-detail-panels", () => ({
  EntityDetailPanels: (props: {
    identityURI?: string;
    source?: { channelID: string; kind: "contact" | "group"; contactID?: string; groupID?: string };
    channelID?: string;
    channelType?: string;
  }) => {
    panelPropsCalls.push(props);
    return (
      <div
        data-testid="entity-detail-panels"
        data-identity-uri={props.identityURI ?? ""}
        data-source-kind={props.source?.kind ?? ""}
        data-source-id={props.source?.contactID ?? props.source?.groupID ?? ""}
      />
    );
  },
}));

const ok = (data: unknown) => ({ data: { code: "ok", data }, response: new Response(null) });

const channel: Channel = {
  id: "ch_discord_1",
  type: "discord",
  name: "Discord",
  online: true,
  morningID: "mo_1",
};

function renderWithQuery(node: React.ReactNode) {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(<QueryClientProvider client={queryClient}>{node}</QueryClientProvider>);
}

beforeEach(() => {
  chooseLocale("zh-Hans");
  panelPropsCalls.length = 0;
});

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

describe("directory-profiles deterministic identity URI", () => {
  it("ContactProfile passes deterministic identityURI to EntityDetailPanels without calling /api/v1/entities", async () => {
    const getSpy = vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/channels/{channelID}/contacts/{contactID}") {
        return ok({ id: "uid_alice", name: "Alice", signature: "Hello" });
      }
      return ok({ items: [], pagination: {} });
    }) as never);
    const postSpy = vi.spyOn(client, "POST").mockResolvedValue(ok({}) as never);

    renderWithQuery(<ContactProfile channel={channel} contactID="uid_alice" canRefresh={false} isAdmin />);

    expect(await screen.findByText("Hello")).toBeTruthy();
    expect(screen.queryByRole("button", { name: /归入档案|Add to People/i })).toBeNull();
    expect(postSpy).not.toHaveBeenCalled();
    expect((getSpy.mock.calls as unknown[][]).some((args) => args[0] === "/api/v1/entities")).toBe(false);
    expect(screen.getByTestId("entity-detail-panels").getAttribute("data-identity-uri")).toBe(
      "morning://channels/ch_discord_1/contacts/uid_alice",
    );
    expect(screen.getByTestId("entity-detail-panels").getAttribute("data-source-kind")).toBe("contact");
    expect(screen.getByTestId("entity-detail-panels").getAttribute("data-source-id")).toBe("uid_alice");
  });

  it("GroupProfile passes canonical encoded group identityURI and removes archive buttons", async () => {
    const getSpy = vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/channels/{channelID}/groups/{groupID}") {
        return ok({ id: "room_1@group", name: "Product Group", announcement: "Daily standup" });
      }
      if (path === "/api/v1/channels/{channelID}/groups/{groupID}/members") {
        return ok({ items: [{ contactID: "member_1", displayName: "Member One" }], total: 1, pagination: {} });
      }
      return ok({ items: [], pagination: {} });
    }) as never);

    renderWithQuery(<GroupProfile channel={channel} groupID="room_1@group" canRefresh={false} isAdmin />);

    expect(await screen.findByText("Daily standup")).toBeTruthy();
    expect(await screen.findByText("Member One")).toBeTruthy();
    expect((getSpy.mock.calls as unknown[][]).some((args) => args[0] === "/api/v1/entities")).toBe(false);
    expect(screen.queryByRole("button", { name: /归入档案|归档此群|Add.*People/i })).toBeNull();
    expect(screen.getByTestId("entity-detail-panels").getAttribute("data-identity-uri")).toBe(
      "morning://channels/ch_discord_1/groups/room_1%40group",
    );
    expect(screen.getByTestId("entity-detail-panels").getAttribute("data-source-kind")).toBe("group");
    expect(screen.getByTestId("entity-detail-panels").getAttribute("data-source-id")).toBe("room_1@group");
  });
});
